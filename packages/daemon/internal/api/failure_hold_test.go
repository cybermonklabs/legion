package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldByFailure writes the hold a failed claim of the worker of key's phase from left before the
// workflow core took failed workers (INFRA-3570 S6): the issue held from from, its task held where it
// stands (recordtest.SeedAt). No release makes this hold now; the tests of what the record answers
// for a held issue start from it, as a store an earlier release left holds it.
func heldByFailure(t *testing.T, h *harness, key string, from phase.Phase) {
	t.Helper()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		issue.Hold = &record.Hold{From: from}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Held)
		return err
	}); err != nil {
		t.Fatalf("hold %s from %s for a failed claim: %v", key, from, err)
	}
}
