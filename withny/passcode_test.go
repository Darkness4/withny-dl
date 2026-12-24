package withny_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// streamJSON is a live stream, as listed by the API or sent by the socket.
	streamJSON = `{"uuid":"stream-uuid","billingMode":"free","price":0}`
	// playlistM3U8 is the smallest playlist of a live stream.
	playlistM3U8 = "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nhttps://playback.test/media.m3u8\n"
)

// newPasscodeClient returns a client to a fake withny, which lists the given
// streams, and replies to a viewer joining the channel with the given packet.
func newPasscodeClient(t *testing.T, streams string, joinReply string) *api.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/streams/with-rooms":
			_, _ = w.Write([]byte(streams))
		case r.URL.Path == "/api/user":
			_, _ = w.Write([]byte(`{"username":"channel"}`))
		case strings.HasPrefix(r.URL.Path, "/channels/"):
			_, _ = w.Write([]byte(`\"streamUUID\":\"channel-uuid\"`))
		case strings.HasSuffix(r.URL.Path, "/playback-url"):
			_, _ = w.Write([]byte(`"https://playback.test/master.m3u8"`))
		case r.URL.Path == "/master.m3u8":
			_, _ = w.Write([]byte(playlistM3U8))
		case r.URL.Path == "/socket.io/":
			assert.Equal(t, "Pass1234", r.URL.Query().Get("passCode"))
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, _, _ = conn.Read(r.Context()) // join
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(joinReply))
			_, _, _ = conn.Read(r.Context()) // wait for the client to leave
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)

	cache := secret.NewMockCache()
	cache.Credentials.SessionToken = "token"
	return api.NewClient(
		&http.Client{Transport: redirectTransport{target}},
		secret.Static{},
		cache,
	)
}

// Context: a channel is watched with a passcode, and goes live in public or in private.
func TestHasNewStreamFindsStreamsWithPasscode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		title     string
		streams   string
		joinReply string
	}{
		{
			"public stream is listed",
			"[" + streamJSON + "]",
			`44/channels,{"message":"revoked","data":{"code":"SESSION_REVOKED"}}`,
		},
		{"private stream is only given by the socket", "[]", `42/channels,["stream",` + streamJSON + `]`},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			t.Parallel()
			// Arrange: a watcher with a passcode.
			client := newPasscodeClient(t, tt.streams, tt.joinReply)
			watcher := withny.NewChannelWatcher(
				&api.Scraper{Client: client},
				&withny.Params{PassCode: "Pass1234"},
				"channel",
			)

			// Act: check if the channel is online.
			res, err := watcher.HasNewStream(context.Background())

			// Assert: the stream is ready to be downloaded.
			require.NoError(t, err)
			assert.True(t, res.HasNewStream)
			assert.Equal(t, "stream-uuid", res.Stream.UUID)
			assert.Len(t, res.Playlists, 1)
		})
	}
}

// Context: a private stream is live, but the user has a wrong passcode or no valid session.
func TestHasNewStreamKeepsPollingWhenPasscodeIsRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		title     string
		joinReply string
		expected  error
	}{
		{"wrong passcode", `42/channels,["passCodeMissing"]`, api.ErrPassCodeRefused},
		{
			"no valid session",
			`44/channels,{"message":"Forbidden because the session is revoked.","data":{"code":"SESSION_REVOKED"}}`,
			api.ErrSessionExpired,
		},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			t.Parallel()
			// Arrange: a watcher with a passcode, on an unlisted stream.
			client := newPasscodeClient(t, "[]", tt.joinReply)
			watcher := withny.NewChannelWatcher(
				&api.Scraper{Client: client},
				&withny.Params{PassCode: "Pass1234"},
				"channel",
			)

			// Act: check if the channel is online.
			start := time.Now()
			res, err := watcher.HasNewStream(context.Background())

			// Assert: nothing to download, without backoff nor waiting for the timeout.
			require.NoError(t, err)
			assert.False(t, res.HasNewStream)
			assert.Less(t, time.Since(start), 4*time.Second)

			// Assert: the client gives the actual reason.
			_, err = api.FetchStreamMetadataSync(context.Background(), client, "channel-uuid", "Pass1234")
			require.ErrorIs(t, err, tt.expected)
		})
	}
}
