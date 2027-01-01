//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// breakHistory leaves a document that no room holds with a history that does not load.
func BreakHistory(t *testing.T, database *store.Store, document string) {
	t.Helper()
	SeedExec(t, database, "the document's owed settlement cleared", `delete from doc_settlements_pending where artifact_id = $1`, document)
	corrupted, err := database.Pool.Exec(context.Background(), `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
	if err != nil || corrupted.RowsAffected() == 0 {
		t.Fatalf("corrupt the document's history: %d rows, %v", corrupted.RowsAffected(), err)
	}
}
