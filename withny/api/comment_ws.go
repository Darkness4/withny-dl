package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"strings"

	"github.com/Darkness4/withny-dl/graphql"
	"github.com/coder/websocket"
	"github.com/rs/zerolog/log"
)

const queryFormat = `subscription MySubscription {
	onPostComment(streamUUID: "%s") {
		streamUUID
		commentUUID
		userUUID
		username
		name
		contentType
		content
		tipAmount
		itemID
		itemName
		itemURI
		animationURI
		itemPower
		itemLifetime
		createdAt
		updatedAt
		deletedAt
	}
}`

// GraphQLEndpoint is the graphql endpoint for the withny chat.
//
// It is hardcoded here, but it can be found in the Next.JS static assets.
const GraphQLEndpoint = "https://n2ngeklqxbg5rhhgiiia7tjzom.appsync-api.ap-northeast-1.amazonaws.com/graphql"

// CommentWebSocket is used to interact with the withny CommentWebSocket.
type CommentWebSocket struct {
	*Client
	url         *neturl.URL
	realtimeURL *neturl.URL
}

// CommentWSResponse is the response from the WebSocket.
type CommentWSResponse struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Payload json.RawMessage `json:"payload"`
}

// NewCommentWebSocket creates a new WebSocket.
func NewCommentWebSocket(
	client *Client,
) *CommentWebSocket {
	u, err := neturl.Parse(GraphQLEndpoint)
	if err != nil {
		panic(err)
	}
	rtURL, err := neturl.Parse(strings.Replace(GraphQLEndpoint, "appsync-api", "appsync-realtime-api", 1))
	if err != nil {
		panic(err)
	}
	u.Scheme = "wss"
	w := &CommentWebSocket{
		Client:      client,
		url:         u,
		realtimeURL: rtURL,
	}
	return w
}

// Dial connects to the WebSocket server.
func (w *CommentWebSocket) Dial(ctx context.Context) (*websocket.Conn, error) {
	log := log.Ctx(ctx).
		With().
		Str("url", w.realtimeURL.String()).
		Logger()
	ctx = log.WithContext(ctx)

	// Build header query which is the base64 encoded value of the json of authorization and host.
	chatToken, err := w.FetchChatToken(ctx)
	if err != nil {
		log.Err(err).Msg("failed to fetch chat token")
		return nil, err
	}
	v := map[string]string{
		"Authorization": "Bearer " + chatToken,
		"Host":          w.url.Host,
	}
	vjson, err := json.Marshal(v)
	if err != nil {
		log.Err(err).Msg("failed to marshal header")
		return nil, err
	}
	vb64 := base64.StdEncoding.EncodeToString(vjson)

	q := w.realtimeURL.Query()
	q.Set("header", vb64)
	q.Set("payload", "e30=")
	w.realtimeURL.RawQuery = q.Encode()

	// Connect to the websocket server
	conn, _, err := websocket.Dial(ctx, w.realtimeURL.String(), &websocket.DialOptions{
		HTTPClient: w.Client.Client,
		HTTPHeader: map[string][]string{
			"Origin":        {"https://www.withny.fun"},
			"User-Agent":    {w.userAgent},
			"Authorization": {"Bearer " + chatToken},
		},
		Subprotocols: []string{"graphql-ws"},
	})
	if err != nil {
		log.Err(err).Msg("failed to dial websocket")
		return nil, err
	}
	conn.SetReadLimit(10485760) // 10 MiB
	return conn, nil
}

// WatchComments listens for comments on the WebSocket.
func (w *CommentWebSocket) WatchComments(
	ctx context.Context,
	conn *websocket.Conn,
	streamID string,
	commentChan chan<- *Comment,
) error {
	log := log.Ctx(ctx).
		With().
		Str("url", w.realtimeURL.String()).
		Logger()
	ctx = log.WithContext(ctx)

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
					log.Info().Msg("websocket closed cleanly")
					return io.EOF
				}
			}
			return err
		}
		switch msgType {
		case websocket.MessageText:
			log.Trace().Str("msg", string(msg)).Msg("ws receive")
			var msgObj CommentWSResponse
			if err := json.Unmarshal(msg, &msgObj); err != nil {
				log.Error().Str("msg", string(msg)).Err(err).Msg("failed to decode")
				continue
			}

			switch msgObj.Type {
			case "connection_ack":
				log.Info().Msg("ws fully connected")
				// Subscribe to comments
				go func() {
					if err := w.Subscribe(ctx, conn, streamID); err != nil {
						log.Err(err).Msg("failed to subscribe")
					}
				}()
			case "start_ack":
				log.Info().Msg("subscription started")
			case "data":
				var resp WSCommentResponse
				if err := json.Unmarshal(msgObj.Payload, &resp); err != nil {
					log.Err(err).Msg("failed to decode comment")
					continue
				}
				commentChan <- &resp.Data.OnPostComment
			case "ka":
				// It's a keep alive message!
			default:
				log.Warn().
					Str("type", msgObj.Type).
					Str("msg", string(msg)).
					Msg("received unhandled msg type")
			}

		default:
			log.Error().
				Int("type", int(msgType)).
				Str("msg", string(msg)).
				Msg("received unhandled msg type")
		}
	}
}

// ConnectionInit initializes the connection to the WebSocket.
func (w *CommentWebSocket) ConnectionInit(ctx context.Context, conn *websocket.Conn) error {
	log := log.Ctx(ctx).
		With().
		Str("url", w.realtimeURL.String()).
		Logger()
	ctx = log.WithContext(ctx)

	initMsgJSON, err := json.Marshal(graphql.ConnectionInit)
	if err != nil {
		log.Err(err).Msg("failed to marshal connection init")
		return err
	}
	return conn.Write(ctx, websocket.MessageText, initMsgJSON)
}

// Subscribe subscribes to the WebSocket.
func (w *CommentWebSocket) Subscribe(
	ctx context.Context,
	conn *websocket.Conn,
	streamID string,
) error {
	log := log.Ctx(ctx).
		With().
		Str("url", w.realtimeURL.String()).
		Logger()
	ctx = log.WithContext(ctx)

	query := graphql.Query{
		Query:     fmt.Sprintf(queryFormat, streamID),
		Variables: map[string]any{},
	}
	jsonQuery, err := json.Marshal(query)
	if err != nil {
		log.Err(err).Msg("failed to marshal query")
		return err
	}
	chatToken, err := w.FetchChatToken(ctx)
	if err != nil {
		log.Err(err).Msg("failed to fetch chat token")
		return err
	}
	msg := graphql.BuildSubscribeMessage(graphql.SubscribeMessagePayload{
		Data: string(jsonQuery),
		Extensions: map[string]any{
			"authorization": map[string]string{
				"Authorization": "Bearer " + chatToken,
				"host":          w.url.Host,
			},
		},
	})
	msgJSON, err := json.Marshal(msg)
	if err != nil {
		log.Err(err).Msg("failed to marshal subscribe message")
		return err
	}
	return conn.Write(ctx, websocket.MessageText, msgJSON)
}
