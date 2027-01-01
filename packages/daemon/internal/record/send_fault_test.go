package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestARowKeepsInItsStoredFormThatAnAttemptGotNoDecision(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	const stored = `{"undecided_before": true}`
	overdue := SendFault{Fault: FaultOverdue, Role: "legion-legion-legion-301-tester", Answer: "no answer in time", Since: now}
	var row OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := NewOutboxRow("LEGION-301", RoleMessage{Role: overdue.Role, Body: "The check failed."}, now)
		must(t, err)
		id, err := records.EnqueueID(t.Context(), tx, queued)
		must(t, err)
		var claimed bool
		row, claimed, err = records.ClaimRow(t.Context(), tx, id, now, time.Minute)
		must(t, err)
		if !claimed {
			t.Fatalf("UNKNOWN: outbox row %d was not claimable", id)
		}
	})
	for _, step := range []struct {
		after     string
		write     func(tx pgx.Tx)
		want      string
		undecided bool
	}{
		{after: "a refusal with no undecided attempt before it", write: func(tx pgx.Tx) {
			must(t, records.NoteOutboxRefusal(t.Context(), tx, row.ID, row.LeaseToken, false))
		}},
		{after: "a refusal with an undecided attempt before it", write: func(tx pgx.Tx) {
			must(t, records.NoteOutboxRefusal(t.Context(), tx, row.ID, row.LeaseToken, true))
		}, want: stored, undecided: true},
		{after: "a fault that a later attempt ended", write: func(tx pgx.Tx) {
			must(t, records.SettleSendFault(t.Context(), tx, row.ID, row.LeaseToken, &overdue))
			must(t, records.SettleSendFault(t.Context(), tx, row.ID, row.LeaseToken, nil))
		}, want: stored, undecided: true},
		{after: "a fault that the daemon dropped", write: func(tx pgx.Tx) {
			must(t, records.SettleSendFault(t.Context(), tx, row.ID, row.LeaseToken, &overdue))
			must(t, records.DropSendFaults(t.Context(), tx, "LEGION", []string{FaultOverdue}))
		}, want: stored, undecided: true},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			step.write(tx)
			var got string
			must(t, tx.QueryRow(t.Context(), `select coalesce(send_fault::text, '') from outbox where id = $1`, row.ID).Scan(&got))
			undecided, err := records.UndecidedBefore(t.Context(), tx, row.ID)
			must(t, err)
			if got != step.want || undecided != step.undecided {
				t.Fatalf("after %s the row holds %q and reads undecided before: %t; want %q and %t", step.after, got, undecided, step.want, step.undecided)
			}
		})
	}
}
