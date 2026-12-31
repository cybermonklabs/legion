//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ReadSeededRequestKeyClaim(t *testing.T, database *store.Store, login, key string, attempt int) core.RequestKeyClaimForTest {
	t.Helper()
	claim := *core.NewRequestKeyClaimForTest(core.RequestKeyClaimFieldsForTest{Login: login, Key: key, Attempt: attempt})
	if err := database.Pool.QueryRow(t.Context(), `
		select created_at from request_keys where login = $1 and idempotency_key = $2
	`, login, key).Scan(&(*core.RequestKeyClaimCreatedAtForTest(&claim))); err != nil {
		t.Fatalf("read the seeded key generation: %v", err)
	}
	return claim
}
