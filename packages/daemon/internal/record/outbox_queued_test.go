package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestOutboxQueuedSaysWhetherARowOfAKindStandsForAnIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	queued := func(issue string, kind OutboxKind) bool {
		t.Helper()
		var got bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.OutboxQueued(ctx, tx, issue, kind)
			must(t, err)
		})
		return got
	}
	if queued("ACME-1", OutboxKindCheckLook) {
		t.Fatal("a check_look row of ACME-1 reads as queued with the outbox empty")
	}

	now := time.Now()
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			issue   string
			payload OutboxPayload
		}{
			{"ACME-1", CheckLook{Look: 1}},
			{"ACME-2", CheckBound{}},
		} {
			queuedRow, err := NewOutboxRow(row.issue, row.payload, now)
			must(t, err)
			must(t, records.Enqueue(ctx, tx, queuedRow))
		}
	})
	for _, tc := range []struct {
		issue string
		kind  OutboxKind
		want  bool
	}{
		{"ACME-1", OutboxKindCheckLook, true},
		{"ACME-1", OutboxKindCheckBound, false},
		{"ACME-2", OutboxKindCheckLook, false},
		{"ACME-2", OutboxKindCheckBound, true},
		{"ACME-3", OutboxKindCheckLook, false},
	} {
		if got := queued(tc.issue, tc.kind); got != tc.want {
			t.Errorf("a %s row of %s reads as queued = %t, want %t", tc.kind, tc.issue, got, tc.want)
		}
	}
}
