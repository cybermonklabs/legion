//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestAuthenticationsStatementsAreCharged: a personal token's request to a route that sends no
// statement of its own (GET /api/v1/whoami) is charged its lookup's time under kind token and its
// token id, and a refused token's request (401) is charged its lookup's time under kind address and
// its client address.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAuthenticationsStatementsAreCharged(t *testing.T) {
	logged := captureLog(t)
	fake := clocktest.New(callerShareStartMinute)
	registry := metrics.New()
	shares := accesslog.NewShares(registry, fake)

	var mu sync.Mutex
	var charges []accesslogtest.Charge
	shares.OnChargeForTest(func(kind, key string, milliseconds int64) {
		mu.Lock()
		charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Milliseconds: milliseconds})
		mu.Unlock()
	})
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
	tok := mintPersonalToken(t, handler, "alice", "whoami-token", nil)

	t.Run("personal token on whoami", func(t *testing.T) {
		beforeCounter := counterMilliseconds(t, registry, "token")
		beforeLines := len(accessLines(t, logged))
		mu.Lock()
		beforeCharges := len(charges)
		mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/whoami = %d, want 200: %s", resp.Code, resp.Body.String())
		}
		line := accessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		mu.Lock()
		got := charges[beforeCharges:]
		mu.Unlock()
		if len(got) != 1 || got[0] != (accesslogtest.Charge{Kind: "token", Key: tok.ID, Milliseconds: timings[0]}) {
			t.Fatalf("charges = %+v, want one charge {token %s %d}", got, tok.ID, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "token") - beforeCounter; rise != timings[0] {
			t.Errorf("token counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})

	t.Run("refused personal token charged to address", func(t *testing.T) {
		const clientAddr = "198.51.100.77"
		beforeCounter := counterMilliseconds(t, registry, "address")
		beforeLines := len(accessLines(t, logged))
		mu.Lock()
		beforeCharges := len(charges)
		mu.Unlock()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.RemoteAddr = clientAddr + ":40001"
		req.Header.Set("Authorization", "Bearer not-a-token")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/v1/whoami with unknown bearer = %d, want 401: %s", resp.Code, resp.Body.String())
		}
		line := accessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("refused token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("refused token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		mu.Lock()
		got := charges[beforeCharges:]
		mu.Unlock()
		if len(got) != 1 || got[0] != (accesslogtest.Charge{Kind: "address", Key: clientAddr, Milliseconds: timings[0]}) {
			t.Fatalf("charges = %+v, want one charge {address %s %d}", got, clientAddr, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "address") - beforeCounter; rise != timings[0] {
			t.Errorf("address counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})
}
