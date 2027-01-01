package okta

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type ctxCapturingRoundTripper struct {
	base    http.RoundTripper
	seenCtx context.Context
}

func (rt *ctxCapturingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.seenCtx = req.Context()
	return rt.base.RoundTrip(req)
}

func TestAPIResponse_NextUsesRequestContext(t *testing.T) {
	type ctxKey string
	const traceKey ctxKey = "trace-id"

	t.Run("stops paging when original request context is canceled", func(t *testing.T) {
		requests := 0
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("after") == "" {
				w.Header().Add("Link", fmt.Sprintf(`<%s/api/v1/users?after=cursor1>; rel="next"`, server.URL))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"id":"u1"}]`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":"u2"}]`))
		}))
		defer server.Close()

		cfg := &Configuration{
			Context:    context.Background(),
			HTTPClient: &http.Client{Timeout: 10 * time.Second},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.AuthorizationMode = "SSWS"
		cfg.Okta.Client.Token = "test-token"
		client := NewAPIClient(cfg)

		ctx, cancel := context.WithCancel(context.Background())
		req, err := client.prepareRequest(ctx, "/api/v1/users", http.MethodGet, nil, map[string]string{"Accept": "application/json"}, nil, nil, nil)
		require.NoError(t, err)
		httpResp, err := client.do(ctx, req)
		require.NoError(t, err)

		var page1 []map[string]string
		apiResp, err := buildResponse(httpResp, client, &page1)
		require.NoError(t, err)
		require.True(t, apiResp.HasNextPage())

		cancel()

		var page2 []map[string]string
		_, err = apiResp.Next(&page2)
		require.Error(t, err)
		require.True(t, errors.Is(err, context.Canceled), "expected context.Canceled, got %v", err)
		require.Equal(t, 1, requests, "canceled context must prevent fetching the next page")
	})

	t.Run("propagates original request context values to Next request", func(t *testing.T) {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("after") == "" {
				w.Header().Add("Link", fmt.Sprintf(`<%s/api/v1/users?after=cursor2>; rel="next"`, server.URL))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"id":"u1"}]`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":"u2"}]`))
		}))
		defer server.Close()

		rt := &ctxCapturingRoundTripper{base: http.DefaultTransport}
		cfg := &Configuration{
			Context:    context.Background(),
			HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.AuthorizationMode = "SSWS"
		cfg.Okta.Client.Token = "test-token"
		client := NewAPIClient(cfg)

		reqCtx := context.WithValue(context.Background(), traceKey, "span-123")
		req, err := client.prepareRequest(reqCtx, "/api/v1/users", http.MethodGet, nil, map[string]string{"Accept": "application/json"}, nil, nil, nil)
		require.NoError(t, err)
		httpResp, err := client.do(reqCtx, req)
		require.NoError(t, err)

		var page1 []map[string]string
		apiResp, err := buildResponse(httpResp, client, &page1)
		require.NoError(t, err)

		rt.seenCtx = nil
		var page2 []map[string]string
		nextResp, err := apiResp.Next(&page2)
		require.NoError(t, err)
		require.NotNil(t, nextResp)
		require.Len(t, page2, 1)
		require.Equal(t, "u2", page2[0]["id"])
		require.NotNil(t, rt.seenCtx)
		require.Equal(t, "span-123", rt.seenCtx.Value(traceKey))
	})

	t.Run("falls back to client config context when response has no request", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":"u2"}]`))
		}))
		defer server.Close()

		rt := &ctxCapturingRoundTripper{base: http.DefaultTransport}
		cfgCtx := context.WithValue(context.Background(), traceKey, "cfg-span")
		cfg := &Configuration{
			Context:    cfgCtx,
			HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt},
			Host:       strings.TrimPrefix(server.URL, "http://"),
			Scheme:     "http",
		}
		cfg.Okta.Client.AuthorizationMode = "SSWS"
		cfg.Okta.Client.Token = "test-token"
		client := NewAPIClient(cfg)

		rawResp := &http.Response{
			Header: http.Header{
				"Link": []string{fmt.Sprintf(`<%s/api/v1/users?after=cursor3>; rel="next"`, server.URL)},
			},
		}
		apiResp := newAPIResponse(rawResp, client, nil)

		var page2 []map[string]string
		_, err := apiResp.Next(&page2)
		require.NoError(t, err)
		require.NotNil(t, rt.seenCtx)
		require.Equal(t, "cfg-span", rt.seenCtx.Value(traceKey))
	})
}
