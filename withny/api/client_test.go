package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Darkness4/withny-dl/notify"
	"github.com/Darkness4/withny-dl/notify/notifier"
	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "embed"
)

type captureNotifier struct {
	calls []string
}

func (c *captureNotifier) Notify(_ context.Context, title, message string, _ int) error {
	c.calls = append(c.calls, title+"|"+message)
	return nil
}

func TestRefreshSessionExpiryAlert(t *testing.T) {
	server := httptest.NewServer(
		http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
			_, _ = res.Write([]byte(`{"direct":0,"group":0}`))
		}),
	)
	reader := secret.Static{SavedCredentials: api.SavedCredentials{SessionToken: "mock-session-token"}}

	newClient := func() (*api.Client, *secret.MockCache, *captureNotifier) {
		mock := secret.NewMockCache()
		mock.Credentials.Hash = reader.Hash()
		capture := &captureNotifier{}
		notifier.Notifier = notify.NewFormatedNotifier(capture, notify.DefaultNotificationFormats)
		return api.NewClient(
			server.Client(),
			reader,
			mock,
			api.WithValidateURL(server.URL),
		), mock, capture
	}
	t.Cleanup(func() {
		notifier.Notifier = notify.NewFormatedNotifier(
			notify.NewDummyNotifier(),
			notify.DefaultNotificationFormats,
		)
	})

	t.Run("no alert when the session is fresh", func(t *testing.T) {
		// Arrange
		impl, _, capture := newClient()

		// Act
		err := impl.RefreshSession(context.Background())

		// Assert
		require.NoError(t, err)
		assert.Empty(t, capture.calls)
	})

	t.Run("alert when the session is about to expire", func(t *testing.T) {
		// Arrange
		impl, mock, capture := newClient()
		mock.Credentials.SessionFirstSeenAt = time.Now().Add(-55 * 24 * time.Hour)

		// Act
		err := impl.RefreshSession(context.Background())
		require.NoError(t, err)
		// A second refresh must not alert again.
		err = impl.RefreshSession(context.Background())

		// Assert
		require.NoError(t, err)
		require.Len(t, capture.calls, 1)
		assert.Contains(t, capture.calls[0], "expires soon")
		assert.True(t, mock.Credentials.SessionExpiryAlerted)
	})
}

func TestRefreshSessionExpired(t *testing.T) {
	server := httptest.NewServer(
		http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
			require.Equal(t, "__Host-withny.sid=mock-session-token", req.Header.Get("Cookie"))
			res.WriteHeader(http.StatusUnauthorized)
		}),
	)
	impl := api.NewClient(
		server.Client(),
		secret.Static{SavedCredentials: api.SavedCredentials{SessionToken: "mock-session-token"}},
		secret.NewMockCache(),
		api.WithValidateURL(server.URL),
	)

	err := impl.RefreshSession(context.Background())

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "expired")
}

func TestGetPlaylistsRetry(t *testing.T) {
	t.Run("retry until failure", func(t *testing.T) {
		// Arrange
		server := httptest.NewServer(
			http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
				res.WriteHeader(http.StatusInternalServerError)
			}),
		)
		impl := api.NewClient(
			server.Client(),
			secret.CredentialsFromEnv{},
			secret.NewMockCache(),
			api.WithClearCredentialCacheOnFailureAfter(5),
		)

		// Act
		playlists, err := impl.GetPlaylists(context.Background(), server.URL, 2)

		// Assert
		assert.ErrorIs(t, err, api.HTTPError{
			Body:   "",
			Status: http.StatusInternalServerError,
			Method: "GET",
			URL:    server.URL,
		})
		assert.Equal(t, 0, len(playlists))
	})

	t.Run("retry until found", func(t *testing.T) {
		// Arrange
		counter := 0
		server := httptest.NewServer(
			http.HandlerFunc(func(res http.ResponseWriter, _ *http.Request) {
				if counter < 3 {
					res.WriteHeader(http.StatusInternalServerError)
				} else {
					_, _ = res.Write([]byte(fixture))
				}
				counter++
			}),
		)
		impl := api.NewClient(
			server.Client(),
			secret.CredentialsFromEnv{},
			secret.NewMockCache(),
			api.WithClearCredentialCacheOnFailureAfter(5),
		)

		// Act
		playlists, err := impl.GetPlaylists(context.Background(), server.URL, 4)

		// Assert
		assert.NoError(t, err)
		assert.Equal(t, expectedStreams, playlists)
	})
}
