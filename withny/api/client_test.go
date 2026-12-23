package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "embed"
)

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
