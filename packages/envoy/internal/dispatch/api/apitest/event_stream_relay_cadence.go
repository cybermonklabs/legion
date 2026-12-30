//go:build testhooks

package apitest

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AwaitNoSettlementPending(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "every document of the setup to be settled (the documents doc_settlements_pending still names)", func() (string, bool) {
		var pending []string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(array_agg(artifact_id::text order by artifact_id), '{}') from doc_settlements_pending
		`).Scan(&pending); err != nil {
			t.Fatalf("read doc_settlements_pending: %v", err)
		}
		return fmt.Sprint(pending), len(pending) == 0
	})
}
