package withny_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Darkness4/withny-dl/notify"
	"github.com/Darkness4/withny-dl/notify/notifier"
	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureNotifier records the titles of the notifications.
type captureNotifier struct{ titles []string }

func (c *captureNotifier) Notify(_ context.Context, title, _ string, _ int) error {
	c.titles = append(c.titles, title)
	return nil
}

// Context: a watched channel goes live with a ticket the user did not buy.
//
// Not parallel: it replaces the global notifier.
func TestHasNewStreamIgnoresStreamWithoutTicket(t *testing.T) {
	// Arrange: a logged-in user, and a live stream refusing its playback URL.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/streams/with-rooms":
			_, _ = w.Write([]byte(`[{"uuid":"suuid","billingMode":"ticket","price":1000,"hasTicket":false}]`))
		case r.URL.Path == "/api/user":
			_, _ = w.Write([]byte(`{"username":"channel"}`))
		case strings.HasSuffix(r.URL.Path, "/playback-url"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(
				`{"status":401,"code":"UNAUTHORIZED","message":"You are not authorized to view the stream."}`,
			))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)

	cache := secret.NewMockCache()
	cache.Credentials.SessionToken = "token"
	client := api.NewClient(
		&http.Client{Transport: redirectTransport{target}},
		secret.Static{},
		cache,
	)
	watcher := withny.NewChannelWatcher(&api.Scraper{Client: client}, &withny.Params{}, "channel")

	capture := &captureNotifier{}
	previous := notifier.Notifier
	notifier.Notifier = notify.NewFormatedNotifier(capture, notify.DefaultNotificationFormats)
	defer func() { notifier.Notifier = previous }()

	// Act: check if the channel is online.
	start := time.Now()
	res, err := watcher.HasNewStream(context.Background())

	// Assert: nothing to download, without error, notification nor backoff.
	require.NoError(t, err)
	assert.False(t, res.HasNewStream)
	assert.Empty(t, capture.titles)
	assert.Less(t, time.Since(start), 10*time.Second)

	// Assert: the client tells this case apart from the other failures.
	_, err = client.GetStreamPlaybackURL(context.Background(), "suuid")
	require.ErrorIs(t, err, api.UnauthorizedError{Body: "You are not authorized to view the stream."})
}
