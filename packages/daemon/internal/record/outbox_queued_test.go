package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The outbox says whether a row of a kind is still queued for an issue (OutboxQueued), whatever its
// lease. It answers false where none is, true once one is queued, and false for a row of another
// issue or of another kind.
func TestOutboxQueuedSaysWhetherARowOfAKindStandsForAnIssue(t *testing.T) {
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
	if queued("ACME-1", OutboxKindCloseRead) {
		t.Fatal("a close_read row of ACME-1 reads as queued with the outbox empty")
	}

	now := time.Now()
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			issue   string
			payload OutboxPayload
		}{
			{"ACME-1", CloseRead{Generation: 1}},
			{"ACME-2", CloseWaitPublish{Generation: 1}},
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
		{"ACME-1", OutboxKindCloseRead, true},
		{"ACME-1", OutboxKindCloseWaitPublish, false},
		{"ACME-2", OutboxKindCloseRead, false},
		{"ACME-2", OutboxKindCloseWaitPublish, true},
		{"ACME-3", OutboxKindCloseRead, false},
	} {
		if got := queued(tc.issue, tc.kind); got != tc.want {
			t.Errorf("a %s row of %s reads as queued = %t, want %t", tc.kind, tc.issue, got, tc.want)
		}
	}
}

func TestTaskBranchAndAttestationReadHaveSeparateQueuePredicates(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	read := TaskAttestationRead{Generation: 2, Task: "review", Attempt: 3, AttestationPosition: 4, AttestationEntry: 5}
	inTx(t, st, func(tx pgx.Tx) {
		branchRow, err := NewOutboxRow("ACME-1", TaskBranch{Generation: 2, Task: "review", Attempt: 3}, time.Now())
		must(t, err)
		must(t, records.Enqueue(ctx, tx, branchRow))
		readRow, err := NewOutboxRow("ACME-2", read, time.Now())
		must(t, err)
		must(t, records.Enqueue(ctx, tx, readRow))

		for _, tc := range []struct {
			issue string
			want  bool
		}{
			{"ACME-1", true},
			{"ACME-2", false},
		} {
			got, err := records.TaskBranchQueued(ctx, tx, tc.issue, 2, "review", 3)
			must(t, err)
			if got != tc.want {
				t.Errorf("TaskBranchQueued(%s) = %t, want %t", tc.issue, got, tc.want)
			}
		}
		for _, tc := range []struct {
			issue string
			read  TaskAttestationRead
			want  bool
		}{
			{"ACME-2", read, true},
			{"ACME-1", read, false},
			{"ACME-2", TaskAttestationRead{Generation: 1, Task: "review", Attempt: 3, AttestationPosition: 4, AttestationEntry: 5}, false},
			{"ACME-2", TaskAttestationRead{Generation: 2, Task: "other", Attempt: 3, AttestationPosition: 4, AttestationEntry: 5}, false},
			{"ACME-2", TaskAttestationRead{Generation: 2, Task: "review", Attempt: 2, AttestationPosition: 4, AttestationEntry: 5}, false},
			{"ACME-2", TaskAttestationRead{Generation: 2, Task: "review", Attempt: 3, AttestationPosition: 3, AttestationEntry: 5}, false},
			{"ACME-2", TaskAttestationRead{Generation: 2, Task: "review", Attempt: 3, AttestationPosition: 4, AttestationEntry: 4}, false},
		} {
			got, err := records.TaskAttestationReadQueued(ctx, tx, tc.issue, tc.read)
			must(t, err)
			if got != tc.want {
				t.Errorf("TaskAttestationReadQueued(%s, %+v) = %t, want %t", tc.issue, tc.read, got, tc.want)
			}
		}
	})
}
