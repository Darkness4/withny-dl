package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"time"

	"github.com/Darkness4/withny-dl/socketio"
	"github.com/Darkness4/withny-dl/utils/strings"
	stdstrings "strings"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

const (
	socketIOURL = "wss://www.withny.fun/socket.io/"

	// sessionRevokedCode is sent by the server when the session is invalid, or
	// when there is none: joining a channel requires to be logged in.
	sessionRevokedCode = "SESSION_REVOKED"
)

// socketConnectError is the payload received when the server refuses the
// client.
type socketConnectError struct {
	Message string `json:"message"`
	Data    struct {
		Code string `json:"code"`
	} `json:"data"`
}

// parseConnectError maps the refusal of the server to an error.
func parseConnectError(payload []byte) error {
	var refusal socketConnectError
	if err := json.Unmarshal(payload, &refusal); err != nil {
		return fmt.Errorf("refused by the server: %s", string(payload))
	}
	if refusal.Data.Code == sessionRevokedCode {
		return fmt.Errorf("%w: %s", ErrSessionExpired, refusal.Message)
	}
	return fmt.Errorf("refused by the server: %s (code=%s)", refusal.Message, refusal.Data.Code)
}

// SessionWebSocket is used to interact with the withny Socket.io session websocket.
type SessionWebSocket struct {
	*Client
	url        *neturl.URL
	streamUUID string
	passCode   string
}

// NewSessionWebSocket creates a new WebSocket.
func NewSessionWebSocket(
	client *Client,
	streamUUID string,
	passCode string,
) *SessionWebSocket {
	u, err := neturl.Parse(socketIOURL)
	if err != nil {
		panic(err)
	}
	u.Scheme = "wss"
	if passCode == "" {
		// This is a bug from withny
		passCode = "undefined"
	}
	w := &SessionWebSocket{
		Client:     client,
		url:        u,
		streamUUID: streamUUID,
		passCode:   passCode,
	}
	return w
}

// Dial connects to the WebSocket server.
func (w *SessionWebSocket) Dial(ctx context.Context) (*websocket.Conn, error) {
	log := log.Ctx(ctx).
		With().
		Str("streamID", w.streamUUID).
		Str("passCode", strings.Censor(w.passCode, 4, "*")).
		Logger()
	// Build header query which is the base64 encoded value of the json of authorization and host.
	creds, err := w.credentialsCache.Get()
	if err != nil {
		log.Err(err).Msg("failed to get cached credentials")
	}
	q := w.url.Query()
	q.Set("uuid", w.streamUUID)
	q.Set("passCode", w.passCode)
	q.Set("EIO", "4")
	q.Set("transport", "websocket")
	w.url.RawQuery = q.Encode()

	headers := map[string][]string{
		"Origin":     {"https://www.withny.fun"},
		"User-Agent": {w.userAgent},
	}
	if creds.SessionToken != "" {
		headers["Cookie"] = []string{sessionCookieName + "=" + creds.SessionToken}
	}

	// Connect to the websocket server
	conn, _, err := websocket.Dial(ctx, w.url.String(), &websocket.DialOptions{
		HTTPClient: w.Client.Client,
		HTTPHeader: headers,
	})
	if err != nil {
		log.Err(err).Msg("failed to dial websocket")
		return nil, err
	}
	conn.SetReadLimit(10485760) // 10 MiB
	return conn, nil
}

// Watch listens on the WebSocket.
//
// It returns ErrSessionExpired when the user is not logged in, and
// ErrPassCodeRefused when the live stream is private and the passcode is wrong.
func (w *SessionWebSocket) Watch(
	ctx context.Context,
	conn *websocket.Conn,
	streams chan<- GetStreamsResponseElement,
) error {
	log := log.Ctx(ctx).
		With().
		Str("streamID", w.streamUUID).
		Str("passCode", strings.Censor(w.passCode, 4, "*")).
		Logger()

	// Connection init
	go func() {
		if err := w.ConnectionInit(ctx, conn); err != nil {
			log.Err(err).Msg("failed to init connection")
		}
	}()

	// Start listening for messages from the websocket server
	for {
		msgType, msg, err := conn.Read(ctx)
		if err != nil {
			if closeError, ok := errors.AsType[websocket.CloseError](err); ok {
				if closeError.Code == websocket.StatusNormalClosure {
					log.Trace().Msg("websocket closed cleanly")
					return io.EOF
				}
			}
			return err
		}
		switch msgType {
		case websocket.MessageText:
			decoded, err := socketio.UnmarshalV4(msg)
			if err != nil {
				log.Trace().Err(err).Str("msg", string(msg)).Msg("failed to unmarshal message")
				continue
			}

			if decoded.Type == socketio.MessageTypeConnectError {
				return parseConnectError(decoded.Payload)
			}

			// We only want one thing: the stream metadata. So we do a precise parsing.

			var payload []json.RawMessage
			if err := json.Unmarshal(decoded.Payload, &payload); err != nil {
				log.Trace().Err(err).Any("msg", decoded).Msg("failed to unmarshal payload")
				continue
			}
			// This event replaces the stream metadata when the passcode is wrong. It
			// has no argument.
			if len(payload) > 0 && string(payload[0]) == `"passCodeMissing"` {
				return ErrPassCodeRefused
			}
			if len(payload) != 2 {
				log.Trace().
					Any("msg", decoded).
					Any("payload", payload).
					Msg("ignoring unwanted payload (wrong size)")
				continue
			}
			var typ string
			if err := json.Unmarshal(payload[0], &typ); err != nil {
				log.Err(err).Any("msg", decoded).Msg("failed to unmarshal payload type")
				continue
			}
			if typ != "stream" {
				log.Trace().
					Any("msg", decoded).
					Str("type", typ).
					Msg("ignoring unwanted payload (wrong type)")
				continue
			}

			var stream GetStreamsResponseElement
			if err := json.Unmarshal(payload[1], &stream); err != nil {
				log.Err(err).Any("msg", decoded).Msg("failed to unmarshal payload")
				continue
			}
			streams <- stream
		}
	}
}

// ConnectionInit initializes the connection to the WebSocket.
func (w *SessionWebSocket) ConnectionInit(ctx context.Context, conn *websocket.Conn) error {
	// The browser joins with a client-generated session ID, echoed back in
	// the "session" event.
	sessionID := stdstrings.ReplaceAll(uuid.New().String(), "-", "")
	return conn.Write(ctx, websocket.MessageText, []byte(`40/channels,{"sessionID":"`+sessionID+`"}`))
}

// FetchStreamMetadataSync will fetch the stream metadata from the server synchronously.
//
// It will hang for 5 seconds before timing out.
func FetchStreamMetadataSync(
	ctx context.Context,
	client *Client,
	streamUUID string,
	passCode string,
) (el GetStreamsResponseElement, err error) {
	ws := NewSessionWebSocket(client, streamUUID, passCode)
	conn, err := ws.Dial(ctx)
	if err != nil {
		return el, fmt.Errorf("failed to dial websocket: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	streamsCh := make(chan GetStreamsResponseElement, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- ws.Watch(ctx, conn, streamsCh)
	}()
	select {
	case err := <-errCh:
		return el, err
	case el := <-streamsCh:
		return el, nil
	case <-time.After(5 * time.Second):
		return el, ErrStreamNotFound
	case <-ctx.Done():
		return el, ctx.Err()
	}
}
