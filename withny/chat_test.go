package withny_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redirectTransport sends every request to the test server.
type redirectTransport struct{ target *url.URL }

func (r redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

func commentMsg(id string) string {
	return fmt.Sprintf(
		`{"type":"data","id":"1","payload":{"data":{"onPostComment":{"commentUUID":%q,"tipAmount":0,"itemPower":null}}}}`,
		id,
	)
}

const nullCommentMsg = `{"type":"data","id":"1","payload":{"data":{"onPostComment":null},"errors":[{"message":"x"}]}}`

// runDownloadChat runs DownloadChat against a fake server. Each connection
// receives the messages at its index, then is dropped if it isn't the last one.
func runDownloadChat(t *testing.T, connections [][]string) (content []byte, passCode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var count atomic.Int32
	var gotPassCode atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/channels/"):
			gotPassCode.Store(r.URL.Query().Get("passCode"))
			_, _ = w.Write([]byte(`\"streamUUID\":\"suuid\"`))
		case r.URL.Path == "/api/chats/token":
			_, _ = w.Write([]byte(`{"token":"token","tokenType":"Bearer"}`))
		default:
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				Subprotocols:       []string{"graphql-ws"},
				InsecureSkipVerify: true,
			})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			idx := int(count.Add(1)) - 1
			if idx >= len(connections) {
				return
			}
			_, _, _ = conn.Read(ctx) // connection_init
			_ = conn.Write(ctx, websocket.MessageText,
				[]byte(`{"type":"connection_ack","payload":{"connectionTimeoutMs":300000}}`))
			_, _, _ = conn.Read(ctx) // start
			for _, msg := range connections[idx] {
				_ = conn.Write(ctx, websocket.MessageText, []byte(msg))
			}
			if idx == len(connections)-1 {
				// Let the client process the messages, then end the download.
				time.Sleep(200 * time.Millisecond)
				cancel()
				return
			}
			if strings.Contains(strings.Join(connections[idx], ""), `"error"`) {
				// The client must leave by itself.
				_, _, _ = conn.Read(ctx)
			}
		}
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)

	client := api.NewClient(
		&http.Client{Transport: redirectTransport{target}},
		secret.Static{},
		secret.NewMockCache(),
	)
	out := filepath.Join(t.TempDir(), "chat.json")

	err = withny.DownloadChat(ctx, api.Scraper{Client: client}, withny.Chat{
		ChannelID:      "channel",
		PassCode:       "1234",
		OutputFileName: out,
	})
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, len(connections), count.Load())

	content, err = os.ReadFile(out)
	require.NoError(t, err)
	passCode, _ = gotPassCode.Load().(string)
	return content, passCode
}

func TestDownloadChat(t *testing.T) {
	tests := []struct {
		title       string
		connections [][]string
		expected    []string
	}{
		{"no comments", [][]string{{}}, []string{}},
		{"valid json", [][]string{{commentMsg("a"), commentMsg("b")}}, []string{"a", "b"}},
		{"null comment is skipped", [][]string{{nullCommentMsg, commentMsg("a")}}, []string{"a"}},
		{
			"reconnects and keeps previous comments",
			[][]string{{commentMsg("a")}, {commentMsg("b")}},
			[]string{"a", "b"},
		},
		{
			"reconnects when the subscription is rejected",
			[][]string{{`{"type":"error","id":"1","payload":{"errors":[]}}`}, {commentMsg("a")}},
			[]string{"a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			t.Parallel()

			content, passCode := runDownloadChat(t, tt.connections)

			var comments []api.Comment
			require.NoError(t, json.Unmarshal(content, &comments), string(content))
			ids := make([]string, 0, len(comments))
			for _, c := range comments {
				ids = append(ids, c.CommentUUID)
			}
			assert.Equal(t, tt.expected, ids)
			assert.Equal(t, "1234", passCode)
		})
	}

	t.Run("fails when the file cannot be created", func(t *testing.T) {
		err := withny.DownloadChat(context.Background(), api.Scraper{}, withny.Chat{
			OutputFileName: filepath.Join(t.TempDir(), "missing", "chat.json"),
		})
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}
