// Package api provide a client for the withny API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Darkness4/withny-dl/notify/notifier"
	"github.com/Darkness4/withny-dl/utils"
	"github.com/Darkness4/withny-dl/utils/useragent"
	"github.com/rs/zerolog/log"
)

const (
	apiURL              = "https://www.withny.fun/api"
	validateURL         = apiURL + "/dm/user/unread"
	userURL             = apiURL + "/user"
	streamsURL          = apiURL + "/streams"
	streamsWithRoomsURL = apiURL + "/streams/with-rooms"
	streamPlaybackURL   = streamsURL + "/%s/playback-url"
	guestPreviewURL     = streamsURL + "/%s/guest-preview"
	chatsTokenURL       = apiURL + "/chats/token"

	// sessionCookieName is the cookie the user dumps from their browser after logging in.
	sessionCookieName = "__Host-withny.sid"

	// sessionLifetime is the assumed lifetime of a session cookie: the login
	// Set-Cookie expires 60 days after the login.
	sessionLifetime = 60 * 24 * time.Hour
	// sessionExpiryWarnBefore alerts this long before the estimated expiry.
	sessionExpiryWarnBefore = 7 * 24 * time.Hour
)

// maintenanceKeyword is used to check if the API is actually in maintenance.
// This is used because Withny returns an OK response even if the API is in maintenance.
const maintenanceKeyword = "メンテナンス"

// mapMaintenanceToHTTPError maps the maintenance keyword to the correct HTTP error.
func mapMaintenanceToHTTPError(url, method, body string) error {
	if strings.Contains(body, maintenanceKeyword) {
		return HTTPError{
			URL:    url,
			Method: method,
			Status: http.StatusServiceUnavailable,
			Body:   "maintenance",
		}
	}
	return nil
}

// HTTPError represents an HTTP error.
type HTTPError struct {
	Status int
	Body   string
	Method string
	URL    string
}

// Error returns the error message.
func (e HTTPError) Error() string {
	return fmt.Sprintf("HTTP error %s %s, code=%d, body=%s", e.Method, e.URL, e.Status, e.Body)
}

// ErrStreamNotFound is when no stream is found when looking for the playback URL.
var ErrStreamNotFound = errors.New("stream not found")

// ErrPassCodeRefused is when a private stream is live, but the passcode is
// missing or wrong.
var ErrPassCodeRefused = errors.New("passcode is missing or wrong")

// ErrSessionExpired is when the session token is no longer valid.
var ErrSessionExpired = errors.New("session expired")

// UnauthorizedError is when the session is not allowed to view a stream, e.g.
// when the stream requires a ticket that the user did not buy.
type UnauthorizedError struct {
	Body string
}

// Error returns the error message.
func (e UnauthorizedError) Error() string {
	return fmt.Sprintf("unauthorized: %s", e.Body)
}

// Credentials is the credentials for the withny API.
//
// The session token is the value of the "__Host-withny.sid" cookie, dumped
// by the user from their browser after logging in.
type Credentials struct {
	SessionToken string
}

// SavedCredentials is the saved credentials given by the user for the withny API.
type SavedCredentials struct {
	SessionToken string `yaml:"sessionToken" json:"sessionToken"`
}

// Hash returns the hash of the credentials.
func (r SavedCredentials) Hash() string {
	return utils.Hash(r)
}

// CredentialsReader is an interface for reading saved credentials.
type CredentialsReader interface {
	Read() (SavedCredentials, error)
}

// CachedCredentials is the information stored in the cached file.
type CachedCredentials struct {
	Credentials

	// Hash is used to invalidate when the original secret changes.
	Hash string

	// SessionFirstSeenAt is when the current session token was first validated.
	// The server never exposes the session expiry, so it is estimated from
	// this date plus sessionLifetime.
	SessionFirstSeenAt time.Time

	// SessionExpiryAlerted is true once the expiry warning has been sent.
	SessionExpiryAlerted bool
}

// CredentialsCache is an interface for caching credentials.
type CredentialsCache interface {
	// Set writes the credentials to a file.
	Set(creds Credentials) error
	// Set writes the credentials to a file, but store the hash of the credentials.
	Init(hash string) error
	// Get reads the credentials from a file.
	Get() (CachedCredentials, error)
	// Invalidate removes the credentials file.
	Invalidate() error
}

// SessionExpiryMarker is optionally implemented by a CredentialsCache to
// support the session expiry warning.
//
// Without it, the warning is disabled, since it would be sent at each refresh.
type SessionExpiryMarker interface {
	// MarkSessionExpiryAlerted records that the session expiry warning was sent.
	MarkSessionExpiryAlerted() error
}

// ClientOptions is the options for the withny API client.
type ClientOptions struct {
	clearCredentialCacheOnFailureAfter int
	userAgent                          string
	loginRetryDelay                    time.Duration
	validateURL                        string
}

// ClientOption is a function that configures the withny API client.
type ClientOption func(*ClientOptions)

// Client is a withny API client.
type Client struct {
	*http.Client
	credentialsReader                  CredentialsReader
	credentialsCache                   CredentialsCache
	clearCredentialCacheOnFailureAfter int
	userAgent                          string
	loginRetryDelay                    time.Duration
	validateURL                        string
}

// WithClearCredentialCacheOnFailureAfter sets the number of times to retry
// before clearing the credentials cache.
func WithClearCredentialCacheOnFailureAfter(i int) ClientOption {
	return func(opts *ClientOptions) {
		opts.clearCredentialCacheOnFailureAfter = i
	}
}

// WithUserAgent sets the user agent for the client.
func WithUserAgent(ua string) ClientOption {
	return func(opts *ClientOptions) {
		opts.userAgent = ua
	}
}

// WithLoginRetryDelay sets the delay between login retries.
func WithLoginRetryDelay(d time.Duration) ClientOption {
	return func(opts *ClientOptions) {
		opts.loginRetryDelay = d
	}
}

// WithValidateURL overrides the URL used to validate the session.
//
// It is meant for testing.
func WithValidateURL(u string) ClientOption {
	return func(opts *ClientOptions) {
		opts.validateURL = u
	}
}

// NewClient creates a new withny API client.
func NewClient(
	client *http.Client,
	reader CredentialsReader,
	cache CredentialsCache,
	opt ...ClientOption,
) *Client {
	if reader == nil {
		log.Warn().Msg("no user and password provided")
	}
	if cache == nil {
		log.Panic().Msg("no credentials cache provided")
	}
	if reader == nil {
		log.Panic().Msg("no credentials reader provided")
	}
	opts := &ClientOptions{}
	for _, o := range opt {
		o(opts)
	}
	if opts.clearCredentialCacheOnFailureAfter == 0 {
		opts.clearCredentialCacheOnFailureAfter = 10
	}
	if opts.userAgent == "" {
		opts.userAgent = useragent.Get()
		log.Info().
			Str("User-Agent", opts.userAgent).
			Msg("no user agent provided, using predefined user agent")
	}
	if opts.loginRetryDelay == 0 {
		opts.loginRetryDelay = 60 * time.Second
	}
	if opts.validateURL == "" {
		opts.validateURL = validateURL
	}
	return &Client{
		Client:                             client,
		credentialsReader:                  reader,
		credentialsCache:                   cache,
		clearCredentialCacheOnFailureAfter: opts.clearCredentialCacheOnFailureAfter,
		userAgent:                          opts.userAgent,
		loginRetryDelay:                    opts.loginRetryDelay,
		validateURL:                        opts.validateURL,
	}
}

// NewAuthRequestWithContext creates a new authenticated request with the given context.
func (c *Client) NewAuthRequestWithContext(
	ctx context.Context,
	method, url string,
	body io.Reader,
) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return nil, err
	}
	creds, err := c.credentialsCache.Get()
	if err != nil {
		// No cache yet (e.g. anonymous mode): make an anonymous request.
		log.Warn().Err(err).Msg("failed to get cached credentials, running anonymously")
		creds = CachedCredentials{}
	}
	// When no session token is provided, the request is made anonymously.
	// Public endpoints (streams, user, guest-preview) accept it.
	if creds.SessionToken != "" {
		req.Header.Set("Cookie", sessionCookieName+"="+creds.SessionToken)
	}
	req.Header.Set("User-Agent", c.userAgent)
	return req, nil
}

// RefreshSession will validate the session token and cache the credentials.
//
// It is **important** to call this function before making any authenticated requests.
func (c *Client) RefreshSession(ctx context.Context) (err error) {
	var creds Credentials

	// Check if cache is valid
	cachedCreds, err := c.credentialsCache.Get()
	if err != nil {
		log.Warn().Err(err).Msg("failed to get cached credentials")
	}
	original, err := c.credentialsReader.Read()
	if err != nil {
		log.Err(err).Msg("failed to read credentials")
		return err
	}
	if cachedCreds.Hash != original.Hash() {
		log.Info().Msg("credentials changed, clearing cache")
		err := c.credentialsCache.Invalidate()
		if err != nil {
			log.Warn().Err(err).Msg("failed to invalidate cache, skipping...")
		}
		cachedCreds = CachedCredentials{}
	}

	// Anonymous mode: no session token provided, only public endpoints are used.
	if original.SessionToken == "" && cachedCreds.SessionToken == "" {
		log.Info().Msg("no session token provided, running anonymously")
		return nil
	}

	switch {
	case cachedCreds.SessionToken != "":
		tries := 0
		for {
			err = c.validateSession(ctx, cachedCreds.SessionToken)
			if err == nil {
				creds = Credentials{SessionToken: cachedCreds.SessionToken}
				break
			}
			if errors.Is(err, ErrSessionExpired) {
				log.Err(err).Msg("session expired, will use provided credentials")
				break
			}
			if apiErr, ok := errors.AsType[HTTPError](err); ok {
				if apiErr.Status == http.StatusServiceUnavailable ||
					apiErr.Status == http.StatusGatewayTimeout ||
					apiErr.Status == http.StatusBadGateway {
					log.Err(err).
						Int("tries", tries).
						Msg("failed with server maintenance error, retrying later without increasing tries")
					time.Sleep(c.loginRetryDelay)
					continue
				}
			}
			if tries < c.clearCredentialCacheOnFailureAfter {
				log.Err(err).
					Int("tries", tries).
					Dur("delay", c.loginRetryDelay).
					Msg("failed to validate session from cache, retrying later")
				tries++
				time.Sleep(c.loginRetryDelay)
				continue
			}
			log.Err(err).
				Msg("failed to validate session from cache, will use provided credentials")
			if err := notifier.NotifyLoginFailed(ctx, err); err != nil {
				log.Err(err).Msg("notify failed")
			}
			if err := c.credentialsCache.Invalidate(); err != nil {
				log.Err(err).Msg("failed to invalidate cache")
			}
			creds, err = c.initSession(ctx)
			break
		}
		if err != nil && !errors.Is(err, ErrSessionExpired) {
			log.Err(err).Msg("failed to validate session")
		} else if err == nil {
			err = nil
		}
		if errors.Is(err, ErrSessionExpired) {
			creds, err = c.initSession(ctx)
		}
	default:
		creds, err = c.initSession(ctx)
	}
	if err != nil {
		log.Err(err).Msg("failed to login")
		return err
	}
	log.Info().Msg("session validated successfully")

	if err := c.credentialsCache.Set(creds); err != nil {
		log.Err(err).Msg("failed to cache credentials")
	}
	c.alertSessionExpirySoon(ctx, creds.SessionToken)
	return nil
}

// alertSessionExpirySoon notifies the user when the session token is about to
// expire. The server never exposes the expiry, so it is estimated from the
// date the token was first validated plus sessionLifetime.
func (c *Client) alertSessionExpirySoon(ctx context.Context, sessionToken string) {
	marker, ok := c.credentialsCache.(SessionExpiryMarker)
	if !ok {
		return
	}
	cached, err := c.credentialsCache.Get()
	if err != nil || cached.SessionToken != sessionToken {
		return
	}
	if cached.SessionFirstSeenAt.IsZero() {
		cached.SessionFirstSeenAt = time.Now()
	}
	expiresAt := cached.SessionFirstSeenAt.Add(sessionLifetime)
	if cached.SessionExpiryAlerted || time.Now().Before(expiresAt.Add(-sessionExpiryWarnBefore)) {
		return
	}
	log.Warn().
		Time("expires_at", expiresAt).
		Msg("session token is about to expire")
	if err := notifier.NotifySessionExpiringSoon(
		ctx,
		expiresAt.Format("2006-01-02"),
	); err != nil {
		log.Err(err).Msg("notify failed")
	}
	if err := marker.MarkSessionExpiryAlerted(); err != nil {
		log.Err(err).Msg("failed to mark session expiry alerted")
	}
}

// initSession reads the credentials provided by the user and validates them.
func (c *Client) initSession(ctx context.Context) (Credentials, error) {
	log.Info().Msg("initial session validation")
	creds, err := c.credentialsReader.Read()
	if err != nil {
		log.Err(err).Msg("failed to read credentials")
		return Credentials{}, err
	}
	if creds.SessionToken == "" {
		return Credentials{}, fmt.Errorf(
			"no session token provided, please log in from your browser and dump the %q cookie value",
			sessionCookieName,
		)
	}
	if err := c.credentialsCache.Init(creds.Hash()); err != nil {
		log.Err(err).Msg("failed to cache credentials")
	}
	if err := c.validateSession(ctx, creds.SessionToken); err != nil {
		if errors.Is(err, ErrSessionExpired) {
			return Credentials{}, fmt.Errorf(
				"session token is expired, please log in from your browser and dump a new %q cookie value",
				sessionCookieName,
			)
		}
		return Credentials{}, err
	}
	return Credentials(creds), nil
}

// validateSession checks that the given session token is still valid by
// hitting a cheap authenticated endpoint.
func (c *Client) validateSession(ctx context.Context, sessionToken string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.validateURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Cookie", sessionCookieName+"="+sessionToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	log := log.With().
		Str("method", "GET").
		Str("url", c.validateURL).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to validate session")
		return err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return err
	}

	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		log.Err(err).Msg("session expired")
		return ErrSessionExpired
	}
	if res.StatusCode != http.StatusOK {
		if res.StatusCode >= http.StatusInternalServerError {
			return HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}
		return fmt.Errorf("unexpected status code: %d", res.StatusCode)
	}

	return mapMaintenanceToHTTPError(req.URL.String(), req.Method, string(body))
}

// GetUser will fetch the user for the given channelID.
func (c *Client) GetUser(ctx context.Context, channelID string) (GetUserResponse, error) {
	u, err := url.Parse(userURL)
	if err != nil {
		panic(err)
	}
	q := u.Query()
	q.Set("username", channelID)
	u.RawQuery = q.Encode()

	req, err := c.NewAuthRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return GetUserResponse{}, err
	}

	log := log.With().
		Str("method", "GET").
		Stringer("url", u).
		Str("channelID", channelID).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to get user")
		return GetUserResponse{}, err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return GetUserResponse{}, err
	}

	if res.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status code: %d", res.StatusCode)
		log.Err(err).
			Str("response", string(body)).
			Int("status", res.StatusCode).
			Msg("unexpected status code")
		if res.StatusCode >= http.StatusInternalServerError {
			return GetUserResponse{}, HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}
		return GetUserResponse{}, err
	}

	if err := mapMaintenanceToHTTPError(req.URL.String(), req.Method, string(body)); err != nil {
		return GetUserResponse{}, err
	}

	var parsed GetUserResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		log.Err(err).
			Str("raw_message", string(body)).
			Msg("failed to decode JSON")
		return GetUserResponse{}, fmt.Errorf("failed to decode GetUser JSON response: %w", err)
	}
	return parsed, err
}

// GetStreams will fetch the streams for the given channelID.
func (c *Client) GetStreams(
	ctx context.Context,
	channelID string,
	passCode string,
) (GetStreamsResponse, error) {
	u, err := url.Parse(streamsWithRoomsURL)
	if err != nil {
		panic(err)
	}
	q := u.Query()
	if channelID != "" {
		q.Set("username", channelID)
	}
	if passCode != "" {
		q.Set("passCode", passCode)
	}
	u.RawQuery = q.Encode()

	req, err := c.NewAuthRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return GetStreamsResponse{}, err
	}

	log := log.With().
		Str("method", "GET").
		Stringer("url", u).
		Str("channelID", channelID).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to get streams")
		return GetStreamsResponse{}, err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return GetStreamsResponse{}, err
	}

	if res.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status code: %d", res.StatusCode)
		log.Err(err).
			Str("response", string(body)).
			Int("status", res.StatusCode).
			Msg("unexpected status code")
		if res.StatusCode >= http.StatusInternalServerError {
			return GetStreamsResponse{}, HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}
		return GetStreamsResponse{}, err
	}

	if err := mapMaintenanceToHTTPError(req.URL.String(), req.Method, string(body)); err != nil {
		return GetStreamsResponse{}, err
	}

	var parsed GetStreamsResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		log.Err(err).
			Str("raw_message", string(body)).
			Msg("failed to decode JSON")
		return GetStreamsResponse{}, fmt.Errorf(
			"failed to decode GetStreams JSON response: %w",
			err,
		)
	}
	return parsed, err
}

// GetStreamPlaybackURL will fetch the playback URL for the given streamID.
//
// When a session token is available, the authenticated playback-url endpoint
// is used. Otherwise, it falls back to the anonymous guest-preview endpoint.
//
// It returns an UnauthorizedError when the user cannot view the stream.
func (c *Client) GetStreamPlaybackURL(ctx context.Context, streamID string) (string, error) {
	cachedCreds, err := c.credentialsCache.Get()
	if err != nil || cachedCreds.SessionToken == "" {
		return c.getGuestPlaybackURL(ctx, streamID)
	}

	u, err := url.Parse(fmt.Sprintf(streamPlaybackURL, streamID))
	if err != nil {
		panic(err)
	}
	req, err := c.NewAuthRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return "", err
	}
	req.Header.Set("Accept", "application/json")

	log := log.With().
		Str("method", "GET").
		Stringer("url", u).
		Str("streamID", streamID).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to get playback URL")
		return "", err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return "", err
	}

	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusUnauthorized:
			var errMsg ErrorResponse
			if err := json.Unmarshal(body, &errMsg); err != nil || errMsg.Message == "" {
				return "", UnauthorizedError{Body: string(body)}
			}
			return "", UnauthorizedError{Body: errMsg.Message}

		case http.StatusInternalServerError:
			var errMsg ErrorResponse
			err = json.Unmarshal(body, &errMsg)
			if err != nil {
				// This is not a json message.
				return "", HTTPError{
					Status: res.StatusCode,
					Body:   string(body),
					Method: req.Method,
					URL:    req.URL.String(),
				}
			}
			if errMsg.Message == "Stream not found" {
				// Is a json message.
				return "", ErrStreamNotFound
			}
			return "", HTTPError{
				Status: res.StatusCode,
				Body:   errMsg.Message,
				Method: req.Method,
				URL:    req.URL.String(),
			}

		default:
			err := fmt.Errorf("unexpected status code: %d", res.StatusCode)
			log.Err(err).
				Str("response", string(body)).
				Int("status", res.StatusCode).
				Msg("unexpected status code")
			if res.StatusCode >= http.StatusInternalServerError {
				return "", HTTPError{
					Status: res.StatusCode,
					Body:   string(body),
					Method: req.Method,
					URL:    req.URL.String(),
				}
			}
			return "", err
		}
	}

	if err := mapMaintenanceToHTTPError(req.URL.String(), req.Method, string(body)); err != nil {
		return "", err
	}

	var parsed string
	if err := json.Unmarshal(body, &parsed); err != nil {
		log.Err(err).
			Str("raw_message", string(body)).
			Msg("failed to decode JSON")
		return "", fmt.Errorf(
			"failed to decode login (with user password) response: %w",
			err,
		)
	}
	return parsed, nil
}

// getGuestPlaybackURL fetches the playback URL anonymously through the
// guest-preview endpoint. The returned URL is short-lived, so it must be
// fetched again for each playlist rotation.
func (c *Client) getGuestPlaybackURL(ctx context.Context, streamID string) (string, error) {
	u, err := url.Parse(fmt.Sprintf(guestPreviewURL, streamID))
	if err != nil {
		panic(err)
	}
	req, err := c.NewAuthRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://www.withny.fun")
	req.Header.Set("Referer", "https://www.withny.fun/")
	req.Header.Set("X-Withny-Request", "1")

	log := log.With().
		Str("method", "POST").
		Stringer("url", u).
		Str("streamID", streamID).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to get guest playback URL")
		return "", err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return "", err
	}

	if res.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status code: %d", res.StatusCode)
		log.Err(err).
			Str("response", string(body)).
			Int("status", res.StatusCode).
			Msg("unexpected status code")
		if res.StatusCode >= http.StatusInternalServerError {
			return "", HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}
		return "", err
	}

	if err := mapMaintenanceToHTTPError(req.URL.String(), req.Method, string(body)); err != nil {
		return "", err
	}

	var parsed GuestPreviewResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		log.Err(err).
			Str("raw_message", string(body)).
			Msg("failed to decode JSON")
		return "", fmt.Errorf("failed to decode guest-preview JSON response: %w", err)
	}
	if parsed.PlaybackURL == "" {
		return "", fmt.Errorf("no playback URL found in guest-preview response")
	}
	return parsed.PlaybackURL, nil
}

// FetchChatToken fetches a Bearer token for the chat (AppSync) API.
//
// It works both anonymously and authenticated.
func (c *Client) FetchChatToken(ctx context.Context) (string, error) {
	req, err := c.NewAuthRequestWithContext(ctx, http.MethodPost, chatsTokenURL, strings.NewReader("{}"))
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://www.withny.fun")
	req.Header.Set("Referer", "https://www.withny.fun/")
	req.Header.Set("X-Withny-Request", "1")

	log := log.With().
		Str("method", "POST").
		Str("url", chatsTokenURL).
		Logger()

	res, err := c.Do(req)
	if err != nil {
		log.Err(err).Msg("failed to fetch chat token")
		return "", err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		log.Err(err).Msg("failed to read body")
		return "", err
	}

	if res.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status code: %d", res.StatusCode)
		log.Err(err).
			Str("response", string(body)).
			Int("status", res.StatusCode).
			Msg("unexpected status code")
		if res.StatusCode >= http.StatusInternalServerError {
			return "", HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}
		return "", err
	}

	var parsed ChatTokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		log.Err(err).
			Str("raw_message", string(body)).
			Msg("failed to decode JSON")
		return "", fmt.Errorf("failed to decode chats/token JSON response: %w", err)
	}
	if parsed.Token == "" {
		return "", fmt.Errorf("no token found in chats/token response")
	}
	return parsed.Token, nil
}

// GetPlaylists will fetch the playlists from the given playbackURL.
func (c *Client) GetPlaylists(
	ctx context.Context,
	playbackURL string,
	playlistRetries int,
) ([]Playlist, error) {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		playbackURL,
		nil,
	)
	if err != nil {
		log.Err(err).Msg("failed to create request")
		return nil, err
	}
	req.Header.Set(
		"Accept",
		"application/x-mpegURL, application/vnd.apple.mpegurl, application/json, text/plain",
	)
	req.Header.Set("Referer", "https://www.withny.fun/")
	req.Header.Set("Origin", "https://www.withny.fun")
	req.Header.Set("User-Agent", c.userAgent)

	log := log.With().
		Str("method", "GET").
		Str("url", playbackURL).
		Logger()

	var respBody io.ReadCloser
	var lastHTTPError HTTPError
	var count int
	for count = 0; count <= playlistRetries; count++ {
		res, err := c.Do(req)
		if err != nil {
			log.Err(err).Msg("failed to get playlists")
			return nil, err
		}

		if res.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()

			if res.StatusCode >= 500 && res.StatusCode < 600 {
				lastHTTPError = HTTPError{
					Status: res.StatusCode,
					Body:   string(body),
					Method: req.Method,
					URL:    req.URL.String(),
				}
				log.Error().
					Str("url", lastHTTPError.URL).
					Int("response.status", lastHTTPError.Status).
					Str("response.body", lastHTTPError.Body).
					Str("method", lastHTTPError.Method).
					Int("count", count).
					Int("playlistRetries", playlistRetries).
					Msg("http error, retrying")
				continue
			}

			log.Error().
				Str("url", req.URL.String()).
				Int("response.status", res.StatusCode).
				Str("response.body", string(body)).
				Str("method", req.Method).
				Msg("http error")
			return nil, HTTPError{
				Status: res.StatusCode,
				Body:   string(body),
				Method: req.Method,
				URL:    req.URL.String(),
			}
		}

		respBody = res.Body
		break
	}
	if count > playlistRetries {
		log.Error().
			Str("url", lastHTTPError.URL).
			Int("response.status", lastHTTPError.Status).
			Str("response.body", lastHTTPError.Body).
			Str("method", req.Method).
			Int("playlistRetries", playlistRetries).
			Msg("giving up after too many http error")
		return nil, lastHTTPError
	}
	defer respBody.Close()

	return ParseM3U8(respBody), nil
}

// RefreshSessionLoop will login to withny and refresh the token when needed.
func (c *Client) RefreshSessionLoop(ctx context.Context, refreshDuration time.Duration) error {
	ticker := time.NewTicker(refreshDuration)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Err(ctx.Err()).
				AnErr("cause", context.Cause(ctx)).
				Msg("context canceled, stopping refresh session loop")
			return ctx.Err()
		case <-ticker.C:
			if err := c.RefreshSession(ctx); err != nil {
				log.Err(err).
					Msg("failed to refresh session to withny, stopping refresh session loop")
				return err
			}
			log.Debug().
				Time("refresh_at", time.Now().Add(refreshDuration)).
				Msg("next refresh scheduled")
			ticker.Reset(refreshDuration)
		}
	}
}
