//go:build integration

package api_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"testing"
	"time"

	_ "embed"

	"github.com/Darkness4/withny-dl/utils/secret"
	"github.com/Darkness4/withny-dl/withny/api"
	"github.com/stretchr/testify/require"
)

func TestCommentWebSocket(t *testing.T) {
	jar, err := cookiejar.New(&cookiejar.Options{})
	require.NoError(t, err)
	hclient := &http.Client{
		Jar:     jar,
		Timeout: time.Minute,
	}
	client := api.NewClient(
		hclient,
		&secret.CredentialsFromEnv{},
		secret.NewFileCache("/tmp/withny-dl-test.json", "withny-dl-test-secret"),
		api.WithClearCredentialCacheOnFailureAfter(5),
	)
	scraper := api.Scraper{client}
	suuid, err := scraper.FetchStreamUUID(
		context.Background(),
		"admin",
		"",
	)
	require.NoError(t, err)
	ws := api.NewCommentWebSocket(client)

	t.Run("WatchComments", func(t *testing.T) {
		ctx := context.Background()
		err := client.RefreshSession(ctx)
		require.NoError(t, err)

		conn, err := ws.Dial(ctx)
		require.NoError(t, err)

		commentsCh := make(chan *api.Comment, 10)
		errCh := make(chan error, 1)
		go func() { errCh <- ws.WatchComments(ctx, conn, suuid, commentsCh) }()

		for {
			select {
			case comment := <-commentsCh:
				t.Log(comment)
			case err := <-errCh:
				require.NoError(t, err)
				return
			case <-time.After(10 * time.Second):
				return
			}
		}
	})
}
