//go:build testhooks

package apitest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
)

var FakeClockEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func KeyedPostContext(ctx context.Context, server *httptest.Server, path, body, key string) (int, string, http.Header, error) {
	request, err := testcall.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		return 0, "", nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, string(answer), response.Header, err
}

type CountingBody struct {
	io.Reader
	ReadField atomic.Int64
}

func (b *CountingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.ReadField.Add(int64(n))
	return n, err
}
