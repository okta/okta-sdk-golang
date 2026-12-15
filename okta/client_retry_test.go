package okta

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v5"
	"github.com/stretchr/testify/require"
)

const backoff429DateLayout = "Mon, 02 Jan 2006 15:04:05 GMT"

// backoff429Response builds a 429 response with the given Date header and one
// header line per X-Rate-Limit-Reset value.
func backoff429Response(date string, resets ...string) *http.Response {
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}
	if date != "" {
		resp.Header.Set("Date", date)
	}
	for _, reset := range resets {
		resp.Header.Add("X-Rate-Limit-Reset", reset)
	}
	return resp
}

// backoff429Client builds a client for a test server. maxBackoff is the cap
// doWithRetries applies to the value returned by Get429BackoffTime.
func backoff429Client(serverURL string, maxRetries int32, maxBackoff int64) *APIClient {
	cfg := &Configuration{
		HTTPClient: &http.Client{Timeout: time.Minute},
		Host:       strings.TrimPrefix(serverURL, "http://"),
		Scheme:     "http",
	}
	cfg.Okta.Client.RateLimit.MaxRetries = maxRetries
	cfg.Okta.Client.RateLimit.MaxBackoff = maxBackoff
	cfg.Okta.Client.AuthorizationMode = "SSWS"
	return NewAPIClient(cfg)
}

func TestGet429BackoffTimeResetHeaders(t *testing.T) {
	requestDate := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	dateHeader := requestDate.Format(backoff429DateLayout)
	requestUnix := requestDate.Unix()
	unix := func(offset int64) string { return strconv.FormatInt(requestUnix+offset, 10) }

	tests := []struct {
		name    string
		date    string
		resets  []string
		want    int64
		wantErr string
	}{
		{name: "reset in the future", date: dateHeader, resets: []string{unix(60)}, want: 61},
		{name: "reset equal to the request date", date: dateHeader, resets: []string{unix(0)}, want: 1},
		{name: "reset one second in the past", date: dateHeader, resets: []string{unix(-1)}, want: 1},
		{name: "reset an hour in the past", date: dateHeader, resets: []string{unix(-3600)}, want: 1},
		{name: "negative reset", date: dateHeader, resets: []string{"-1"}, want: 1},
		{name: "minimum int64 reset", date: dateHeader, resets: []string{strconv.FormatInt(math.MinInt64, 10)}, want: 1},
		{name: "earliest of several resets", date: dateHeader, resets: []string{unix(300), unix(30)}, want: 31},
		{name: "earliest of several resets, earliest first", date: dateHeader, resets: []string{unix(30), unix(300)}, want: 31},
		{name: "earliest of several resets, three headers", date: dateHeader, resets: []string{unix(300), unix(30), unix(120)}, want: 31},
		{name: "several resets, earliest in the past", date: dateHeader, resets: []string{unix(300), unix(-10)}, want: 1},
		{name: "longest representable backoff", date: dateHeader, resets: []string{unix(maxBackoffSeconds - 1)}, want: maxBackoffSeconds},
		{name: "backoff one second past the range of a duration", date: dateHeader, resets: []string{unix(maxBackoffSeconds)}, wantErr: "X-Rate-Limit-Reset header is out of range"},
		{name: "maximum int64 reset", date: dateHeader, resets: []string{strconv.FormatInt(math.MaxInt64, 10)}, wantErr: "X-Rate-Limit-Reset header is out of range"},
		{name: "maximum int64 reset with a date before 1970", date: "Wed, 31 Dec 1969 00:00:00 GMT", resets: []string{strconv.FormatInt(math.MaxInt64, 10)}, wantErr: "X-Rate-Limit-Reset header is out of range"},
		{name: "reset beyond int64", date: dateHeader, resets: []string{"9223372036854775808"}, wantErr: "X-Rate-Limit-Reset header is missing or invalid"},
		{name: "missing reset header", date: dateHeader, wantErr: "X-Rate-Limit-Reset header is missing or invalid"},
		{name: "invalid reset header", date: dateHeader, resets: []string{"soon"}, wantErr: "X-Rate-Limit-Reset header is missing or invalid"},
		{name: "one invalid reset header among valid ones", date: dateHeader, resets: []string{unix(30), "soon"}, wantErr: "X-Rate-Limit-Reset header is missing or invalid"},
		{name: "missing date header", resets: []string{unix(30)}, wantErr: "date header is missing or invalid"},
		{name: "invalid date header", date: "not a date", resets: []string{unix(30)}, wantErr: "date header is missing or invalid"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Get429BackoffTime(backoff429Response(tt.date, tt.resets...))
			if tt.wantErr == "" {
				require.NoError(t, err)
				require.Equal(t, tt.want, got)
				return
			}
			require.Zero(t, got)
			require.ErrorContains(t, err, tt.wantErr)
			var permanent *backoff.PermanentError
			require.ErrorAs(t, err, &permanent)
		})
	}
}

func TestDoWithRetriesWaitsWhenResetTimeHasPassed(t *testing.T) {
	var attemptCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attemptCount.Add(1) == 1 {
			now := time.Now().UTC()
			w.Header().Set("Date", now.Format(backoff429DateLayout))
			w.Header().Set("X-Rate-Limit-Reset", strconv.FormatInt(now.Add(-time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// The cap is deliberately generous: the one second wait has to come from
	// the floor in Get429BackoffTime, not from the cap.
	client := backoff429Client(server.URL, 3, 30)

	req, err := http.NewRequest(http.MethodGet, server.URL+"/test", nil)
	require.NoError(t, err)

	start := time.Now()
	resp, err := client.doWithRetries(context.Background(), req)
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int32(2), attemptCount.Load())
	require.GreaterOrEqual(t, elapsed, time.Second)
}

func TestDoWithRetriesUsesEarliestResetHeader(t *testing.T) {
	var attemptCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attemptCount.Add(1) == 1 {
			now := time.Now().UTC()
			w.Header().Set("Date", now.Format(backoff429DateLayout))
			// The first header resets in 20 seconds, a later one in 1 second.
			w.Header().Add("X-Rate-Limit-Reset", strconv.FormatInt(now.Add(20*time.Second).Unix(), 10))
			w.Header().Add("X-Rate-Limit-Reset", strconv.FormatInt(now.Add(time.Second).Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := backoff429Client(server.URL, 3, 30)

	req, err := http.NewRequest(http.MethodGet, server.URL+"/test", nil)
	require.NoError(t, err)

	start := time.Now()
	resp, err := client.doWithRetries(context.Background(), req)
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, int32(2), attemptCount.Load())
	// The later header gives 1 - 0 + 1 = 2 seconds. Reading only the first
	// header would give 21 seconds.
	require.GreaterOrEqual(t, elapsed, 2*time.Second)
	require.Less(t, elapsed, 15*time.Second)
}

func TestDoWithRetriesRejectsUnrepresentableReset(t *testing.T) {
	var attemptCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attemptCount.Add(1)
		w.Header().Set("Date", time.Now().UTC().Format(backoff429DateLayout))
		w.Header().Set("X-Rate-Limit-Reset", strconv.FormatInt(math.MaxInt64, 10))
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	client := backoff429Client(server.URL, 3, 1)

	// The deadline only stops a regression from hanging the suite. A retry
	// loop that waits instead of rejecting runs into it, and then fails the
	// assertions below, rather than passing on the context error.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/test", nil)
	require.NoError(t, err)

	resp, err := client.doWithRetries(ctx, req)

	require.Nil(t, resp)
	require.ErrorContains(t, err, "X-Rate-Limit-Reset header is out of range")
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, context.Canceled)
	require.Equal(t, int32(1), attemptCount.Load())
}

func generatePrivateKeyPem() ([]byte, error) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("failed to generate private key: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)}), nil
}

func TestAPIClient_doWithRetries(t *testing.T) {
	t.Run("successful request without retries", func(t *testing.T) {
		attemptCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("success"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		resp, err := client.doWithRetries(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "success", string(body))
		require.Equal(t, 1, attemptCount)
	})

	t.Run("retry on 429 Too Many Requests", func(t *testing.T) {
		attemptCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			if attemptCount == 1 {
				// First attempt returns 429
				w.Header().Set("Date", time.Now().Format("Mon, 02 Jan 2006 15:04:05 GMT"))
				w.Header().Set("X-Rate-Limit-Reset", "1")
				w.Header().Set("X-Okta-Request-Id", "test-request-id")
				w.WriteHeader(http.StatusTooManyRequests)
				w.Write([]byte("rate limited"))
				return
			}

			// Second attempt succeeds
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("success after retry"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		resp, err := client.doWithRetries(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, 2, attemptCount)

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, "success after retry", string(body))

		// Verify retry headers were added
		require.Equal(t, "test-request-id", req.Header.Get("X-Okta-Retry-For"))
		require.Equal(t, "1", req.Header.Get("X-Okta-Retry-Count"))
	})

	t.Run("no retry on permanent error", func(t *testing.T) {
		attemptCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte("bad request"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		resp, err := client.doWithRetries(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
		// Should only attempt once since 400 is not a retryable error
		require.Equal(t, 1, attemptCount)
	})

	t.Run("request body is rewound on retry", func(t *testing.T) {
		attemptCount := 0
		requestBodies := make([][]byte, 0)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			body, _ := io.ReadAll(r.Body)
			requestBodies = append(requestBodies, body)
			if attemptCount == 1 {
				// First attempt returns 429
				w.Header().Set("Date", time.Now().Format("Mon, 02 Jan 2006 15:04:05 GMT"))
				w.Header().Set("X-Rate-Limit-Reset", "1")
				w.Header().Set("X-Okta-Request-Id", "test-request-id")
				w.WriteHeader(http.StatusTooManyRequests)
				w.Write([]byte("rate limited"))
				return
			}

			// Second attempt succeeds
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("success"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		bodyContent := []byte("test body content")
		req, err := http.NewRequest("POST", server.URL+"/test", bytes.NewReader(bodyContent))
		require.NoError(t, err)

		resp, err := client.doWithRetries(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		// Verify body was sent correctly in both attempts
		require.Equal(t, 2, len(requestBodies))
		require.Equal(t, bodyContent, requestBodies[0])
		require.Equal(t, bodyContent, requestBodies[1])
		require.Equal(t, 2, attemptCount)
	})

	t.Run("token retries for PrivateKey mode", func(t *testing.T) {
		attemptCount := 0
		authRequestCount := 0
		mockTokenResponse := &RequestAccessToken{
			AccessToken: "test-access-token",
			ExpiresIn:   3600,
			TokenType:   "DPoP",
			Scope:       "test-scope",
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth2/v1/token" && authRequestCount == 0 {
				authRequestCount++
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte("invalid_dpop_proof"))
				return
			}
			if r.URL.Path == "/oauth2/v1/token" && authRequestCount == 1 {
				authRequestCount++
				w.Header().Set("Dpop-Nonce", "test-nonce")
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte("use_dpop_nonce"))
				return
			}
			if r.URL.Path == "/oauth2/v1/token" && authRequestCount == 2 {
				w.Header().Set("Content-Type", "application/json")
				require.NoError(t, json.NewEncoder(w).Encode(mockTokenResponse))
				return
			}
			if r.URL.Path == "/oauth2/v1/token" && authRequestCount == 3 {
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte("internal_server_error"))
				return
			}

			attemptCount++
			if attemptCount == 1 {
				// First attempt returns 429
				w.Header().Set("Date", time.Now().Format("Mon, 02 Jan 2006 15:04:05 GMT"))
				w.Header().Set("X-Rate-Limit-Reset", "1")
				w.Header().Set("X-Okta-Request-Id", "test-request-id")
				w.WriteHeader(http.StatusTooManyRequests)
				w.Write([]byte("rate limited"))
				return
			}

			// Second attempt succeeds
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("success"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "PrivateKey"
		cfg.Okta.Client.OrgUrl = server.URL
		cfg.Okta.Client.ClientId = "test-client-id"
		privateKeyPem, err := generatePrivateKeyPem()
		require.NoError(t, err)
		cfg.Okta.Client.PrivateKey = string(privateKeyPem)

		client := NewAPIClient(cfg)

		// Set some values in token cache
		client.tokenCache.Set(AccessTokenCacheKey, "cached-token", 5*time.Minute)
		client.tokenCache.Set(DpopAccessTokenNonce, "cached-nonce", 5*time.Minute)
		client.tokenCache.Set(DpopAccessTokenPrivateKey, "cached-key", 5*time.Minute)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		// The request will attempt retry, and cache should be cleared on retry
		_, err = client.doWithRetries(context.Background(), req)
		require.NoError(t, err)

		require.Equal(t, 2, attemptCount)

		refreshed, found := client.tokenCache.Get(AccessTokenCacheKey)
		require.True(t, found)
		require.Equal(t, fmt.Sprintf("%s %s", mockTokenResponse.TokenType, mockTokenResponse.AccessToken), refreshed)

		refreshedNonce, found := client.tokenCache.Get(DpopAccessTokenNonce)
		require.True(t, found)
		require.Equal(t, "test-nonce", refreshedNonce)

		refreshedPrivateKey, found := client.tokenCache.Get(DpopAccessTokenPrivateKey)
		require.True(t, found)

		_, ok := refreshedPrivateKey.(*rsa.PrivateKey)
		require.True(t, ok)
	})

	t.Run("respects max retries limit", func(t *testing.T) {
		attemptCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			// Always return 429
			w.Header().Set("Date", time.Now().Format("Mon, 02 Jan 2006 15:04:05 GMT"))
			w.Header().Set("X-Rate-Limit-Reset", "1")
			w.Header().Set("X-Okta-Request-Id", "test-request-id")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte("rate limited"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 2
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		_, err = client.doWithRetries(context.Background(), req)
		// Should eventually fail after max retries
		require.Error(t, err)
		// Should attempt initial request + max retries
		require.Equal(t, attemptCount, 3)
	})

	t.Run("handles request with nil body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("success"))
		}))
		defer server.Close()

		cfg := &Configuration{
			HTTPClient: &http.Client{Timeout: 1 * time.Minute},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.RateLimit.MaxRetries = 3
		cfg.Okta.Client.RateLimit.MaxBackoff = 1
		cfg.Okta.Client.AuthorizationMode = "SSWS"

		client := NewAPIClient(cfg)

		req, err := http.NewRequest("GET", server.URL+"/test", nil)
		require.NoError(t, err)

		resp, err := client.doWithRetries(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)
	})
}
