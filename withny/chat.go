package withny

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	chatReconnectMinDelay = time.Second
	chatReconnectMaxDelay = time.Minute
)

// Chat encapsulates the withny chat.
type Chat struct {
	ChannelID      string
	PassCode       string
	OutputFileName string
}

// DownloadChat downloads a withny chat.
//
// It reconnects on failure, and only returns when the context is canceled or
// when the output file cannot be created.
func DownloadChat(ctx context.Context, scraper api.Scraper, chat Chat) error {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "withny.downloadChat", trace.WithAttributes(
		attribute.String("channel_id", chat.ChannelID),
		attribute.String("fname", chat.OutputFileName),
	))
	defer span.End()

	// Create the file first: comments are useless if they cannot be written.
	file, err := os.Create(chat.OutputFileName)
	if err != nil {
		log.Err(err).Msg("failed to create file, cannot write comments")
		return err
	}
	defer file.Close()

	commentsCh := make(chan *api.Comment, commentBufMax)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		if err := writeComments(file, commentsCh); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			log.Err(err).Msg("failed to write comments")
		}
	}()
	// Wait for the remaining comments to be written before closing the file.
	defer func() {
		close(commentsCh)
		<-writerDone
	}()

	// The server may close the connection at any time, so reconnect until the
	// context is canceled.
	ws := api.NewCommentWebSocket(scraper.Client)
	var suuid string
	delay := chatReconnectMinDelay
	for {
		start := time.Now()
		if suuid == "" {
			suuid, err = scraper.FetchStreamUUID(ctx, chat.ChannelID, chat.PassCode)
		}
		if suuid != "" {
			err = watchChat(ctx, ws, suuid, commentsCh)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// The connection was healthy, so this is not a repeated failure.
		if time.Since(start) > chatReconnectMaxDelay {
			delay = chatReconnectMinDelay
		}
		log.Warn().
			Err(err).
			Str("channelID", chat.ChannelID).
			Dur("delay", delay).
			Msg("chat disconnected, reconnecting")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, chatReconnectMaxDelay)
	}
}

// watchChat connects to the chat and forwards the comments until disconnected.
func watchChat(
	ctx context.Context,
	ws *api.CommentWebSocket,
	suuid string,
	commentsCh chan<- *api.Comment,
) error {
	conn, err := ws.Dial(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	return ws.WatchComments(ctx, conn, suuid, commentsCh)
}

// writeComments writes the comments as a JSON array, with one comment per line.
//
// It always drains the channel, even if writing fails.
func writeComments(w io.Writer, comments <-chan *api.Comment) error {
	_, firstErr := io.WriteString(w, "[\n")
	sep := ""
	for comment := range comments {
		jsonData, err := json.Marshal(comment)
		if err != nil {
			log.Err(err).Msg("failed to marshal comment")
			continue
		}
		if _, err := io.WriteString(w, sep+string(jsonData)); err != nil {
			log.Err(err).Msg("failed to write comment")
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sep = ",\n"
	}
	end := "]\n"
	if sep != "" {
		end = "\n]\n"
	}
	if _, err := io.WriteString(w, end); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}
