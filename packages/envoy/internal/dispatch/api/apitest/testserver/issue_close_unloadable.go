//go:build testhooks

package testserver

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func MakeDocumentUnloadable(t *testing.T, f RepairFixture, document string) int64 {
	t.Helper()
	ctx := context.Background()
	if err := f.Documents.Evict(ctx, document); err != nil {
		t.Fatalf("evict the notes: %v", err)
	}
	if _, err := f.Database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, document); err != nil {
		t.Fatalf("clear the notes' owed settlement: %v", err)
	}
	corrupted, err := f.Database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("corrupt the notes' history: %v", err)
	}
	if _, err := docs.NewPgVersioned(f.Database).LoadDocument(ctx, document); !errors.Is(err, docs.ErrDocumentUnloadable) {
		t.Fatalf("load the corrupted notes: %v, want ErrDocumentUnloadable", err)
	}
	return corrupted.RowsAffected()
}
