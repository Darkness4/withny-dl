//go:build contract

package api_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"os"
	"testing"
	"time"

	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/joho/godotenv"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
)

func init() {
	log.Logger = log.Logger.With().Caller().Logger()
	_ = godotenv.Load(".env")
	_ = godotenv.Load(".env.test")
}

func findAnyLiveStream(t *testing.T, client *api.Client, passCode string) (username string) {
	streams, err := client.GetStreams(context.Background(), "", passCode)
	require.NoError(t, err)

	if len(streams) == 0 {
		t.Skip("No live streams found")
	}

	// Find a live stream that is not restricted
	for _, stream := range streams {
		if stream.Price.String() == "0" {
			channelID := stream.Cast.AgencySecret.Username
			if stream.Cast.User.Username != "" {
				channelID = stream.Cast.User.Username
			}
			return channelID
		}
	}

	channelID := streams[0].Cast.AgencySecret.Username
	if streams[0].Cast.User.Username != "" {
		channelID = streams[0].Cast.User.Username
	}
	return channelID
}

func TestClient(t *testing.T) {
	// Arrange
	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)
	hclient := &http.Client{Jar: jar, Timeout: time.Minute}
	credReader := &secret.CredentialsFromEnv{}
	client := api.NewClient(
		hclient,
		credReader,
		secret.NewFileCache("/tmp/withny-dl-test.json", "withny-dl-test-secret"),
		api.WithClearCredentialCacheOnFailureAfter(5),
	)
	passCode := ""
	anonymous := os.Getenv("WITHNY_SESSION_TOKEN") == ""

	// Normalize the cache state: when no token is provided, a stale cached
	// session (e.g. restored from CI secrets) is invalidated.
	// Act
	err = client.RefreshSession(context.Background())

	// Assert
	require.NoError(t, err)

	// Anonymous endpoints are public since the cookie-session migration.
	t.Run("Anonymous: Get streams", func(t *testing.T) {
		// Act
		streams, err := client.GetStreams(context.Background(), "", passCode)

		// Assert
		require.NoError(t, err)
		if len(streams) == 0 {
			t.Skip("No live streams found")
		}

		// Guard against API schema drift: the fields the downloader relies on
		// must be present and well-formed.
		for _, stream := range streams {
			require.NotEmpty(t, stream.UUID, "stream uuid")
			require.NotEmpty(t, stream.Title, "stream title")
			require.NotEmpty(t, stream.Cast, "stream cast")
			require.False(t, stream.StartedAt.IsZero(), "stream startedAt")
			require.NotEmpty(t, stream.Price.String(), "stream price")
			require.NotEmpty(t, stream.Cast.User.Username+stream.Cast.AgencySecret.Username, "cast username")
		}
	})

	t.Run("Anonymous: Get user", func(t *testing.T) {
		// Act
		user, err := client.GetUser(context.Background(), "admin")

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, user.UUID)
		require.Equal(t, "admin", user.Username)
	})

	t.Run("Anonymous: Get playback URL via guest-preview", func(t *testing.T) {
		// Arrange
		streams, err := client.GetStreams(context.Background(), "", passCode)
		require.NoError(t, err)
		if len(streams) == 0 {
			t.Skip("No live streams found")
		}

		// Act
		playbackURL, err := client.GetStreamPlaybackURL(context.Background(), streams[0].UUID)
		require.NoError(t, err)

		playlists, err := client.GetPlaylists(context.Background(), playbackURL, 0)

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, playbackURL)
		require.NotEmpty(t, playlists)
	})

	t.Run("Anonymous: Fetch chat token", func(t *testing.T) {
		// Act
		token, err := client.FetchChatToken(context.Background())

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, token)
	})

	// Authenticated endpoints require a session token.
	if anonymous {
		t.Log("no WITHNY_SESSION_TOKEN provided, skipping authenticated tests")
		return
	}

	t.Run("RefreshSession", func(t *testing.T) {
		// Act
		err = client.RefreshSession(context.Background())

		// Assert
		require.NoError(t, err)
	})

	// The socket.io /channels namespace requires a valid session
	// (anonymous joins get SESSION_REVOKED).
	t.Run("Fetch stream metadata via socket.io", func(t *testing.T) {
		// Arrange
		streams, err := client.GetStreams(context.Background(), "", passCode)
		require.NoError(t, err)
		if len(streams) == 0 {
			t.Skip("No live streams found")
		}

		// Act
		stream, err := api.FetchStreamMetadataSync(
			context.Background(),
			client,
			streams[0].UUID,
			passCode,
		)

		// Assert
		require.NoError(t, err)
		require.Equal(t, streams[0].UUID, stream.UUID)
		require.NotEmpty(t, stream.Title)
	})

	t.Run("Get user", func(t *testing.T) {
		// Arrange
		const fixture = "admin"
		const expectedUUID = "b4fa8557-7423-4fde-aec0-54775cea6f74"
		err = client.RefreshSession(context.Background())
		require.NoError(t, err)

		// Act
		user, err := client.GetUser(context.Background(), fixture)

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, user.ID)
		require.NotEmpty(t, user.UUID)
		require.Equal(t, expectedUUID, user.UUID)
		require.NotEmpty(t, user.Username)
		require.Equal(t, fixture, user.Username)
		require.NotEmpty(t, user.Name)
	})

	t.Run("Get streams", func(t *testing.T) {
		// Arrange
		username := findAnyLiveStream(t, client, passCode)
		err = client.RefreshSession(context.Background())
		require.NoError(t, err)

		// Act
		streams, err := client.GetStreams(context.Background(), username, passCode)

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, streams)
		require.Greater(t, len(streams), 0)
	})

	t.Run("Get stream playback URL", func(t *testing.T) {
		// Arrange
		err = client.RefreshSession(context.Background())
		require.NoError(t, err)

		streams, err := client.GetStreams(
			context.Background(),
			findAnyLiveStream(t, client, passCode),
			passCode,
		)
		require.NoError(t, err)
		require.Greater(t, len(streams), 0)

		// Act
		playbackURL, err := client.GetStreamPlaybackURL(context.Background(), streams[0].UUID)

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, playbackURL)
	})

	t.Run("Get playlists", func(t *testing.T) {
		// Arrange
		err = client.RefreshSession(context.Background())
		require.NoError(t, err)

		streams, err := client.GetStreams(
			context.Background(),
			findAnyLiveStream(t, client, passCode),
			passCode,
		)
		require.NoError(t, err)
		require.Greater(t, len(streams), 0)

		playbackURL, err := client.GetStreamPlaybackURL(context.Background(), streams[0].UUID)
		require.NoError(t, err)

		// Act
		playlists, err := client.GetPlaylists(context.Background(), playbackURL, 0)

		// Assert
		require.NoError(t, err)
		require.NotEmpty(t, playlists)
		require.Greater(t, len(playlists), 0)
	})
}
