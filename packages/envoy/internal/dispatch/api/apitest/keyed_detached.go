//go:build testhooks

package apitest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var FakeClockEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func KeyedPostContext(ctx context.Context, server *httptest.Server, path, body, key string) (int, string, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(body))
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

func SettleDocumentNow(t *testing.T, documents *docs.Service, database *store.Store, artifactID string) {
	t.Helper()
	documents.SettleNow(artifactID)
	ctx := testwait.Context(t)
	testwait.Until(t, "the document's settlement to clear its pending row", func() (bool, bool) {
		var pending bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, artifactID).Scan(&pending); err != nil {
			t.Fatalf("read the document's pending settlement: %v", err)
		}
		return pending, !pending
	})
}
