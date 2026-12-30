package record_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheOrderingRuleHoldsOnlyTheArchitectsSuspension(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const issue = "LEGION-208"
	const taskFinished = `"kind":"task-finished","role":"architect","taskFinished":{"task":"a","generation":1,"ended":"done"}`
	must(t, store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		write := func(row OutboxRow) int64 {
			t.Helper()
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			return id
		}
		enqueue := func(payload OutboxPayload) int64 {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			return write(row)
		}
		notice := write(OutboxRow{Issue: issue, Kind: OutboxKindNotice, NextAt: now.Add(time.Hour), Payload: []byte(`{` + taskFinished + `}`)})
		worker := enqueue(SuperviseRequest{Op: "end_session", Tree: issue, Role: claim.RolePlanner, Generation: 1})
		start := enqueue(SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1})
		closing := []struct {
			name string
			id   int64
		}{
			{"architect end_session", enqueue(SuperviseRequest{Op: "end_session", Tree: issue, Role: claim.RoleArchitect, Generation: 1})},
			{"issue_suspend", enqueue(IssueSuspend{Tree: issue, Generation: 1, TreeGeneration: 1})},
			{"linger_close", enqueue(LingerClose{Generation: 1})},
		}

		claimAndFinish := func(name string, id int64, at time.Time, want bool) {
			t.Helper()
			row, got, err := records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if got != want {
				t.Errorf("claim %s row %d = %t, want %t", name, id, got, want)
			}
			if got {
				must(t, records.FinishLeasedOutbox(ctx, tx, id, row.LeaseToken))
			}
		}
		checkHeld := func(waitsOn int64) {
			t.Helper()
			held, err := records.HeldRows(ctx, tx, "LEGION", issue, now)
			must(t, err)
			if len(held) != len(closing) {
				t.Errorf("held rows = %+v, want the three closing rows waiting for notice %d", held, waitsOn)
				return
			}
			for i, row := range closing {
				if held[i].ID != row.id || held[i].WaitsOn != waitsOn {
					t.Errorf("held row %d = %+v, want %s row %d waiting for notice %d", i, held[i], row.name, row.id, waitsOn)
				}
			}
		}

		claimAndFinish("worker end_session", worker, now, true)
		claimAndFinish("architect start", start, now, true)
		for _, row := range closing {
			claimAndFinish(row.name, row.id, now, false)
		}
		checkHeld(notice)
		if t.Failed() {
			return nil
		}
		claimAndFinish("task-finished notice at its retry", notice, now.Add(time.Hour), true)
		resend := write(OutboxRow{Issue: issue, Kind: OutboxKindNotice, NextAt: now,
			Payload: fmt.Appendf(nil, `{%s,"resend_of":%d,"resends":1}`, taskFinished, notice)})
		for _, row := range closing {
			claimAndFinish(row.name, row.id, now, false)
		}
		checkHeld(resend)
		if t.Failed() {
			return nil
		}
		claimAndFinish("resent task-finished notice", resend, now, true)
		for _, row := range closing {
			claimAndFinish(row.name, row.id, now, true)
		}
		return nil
	}))
}

// TestATaskFinishedNoticeQueuedAfterTheCloseHoldsNoneOfItsTeardown drives the order
// TestTheOrderingRuleHoldsOnlyTheArchitectsSuspension leaves out: the close's teardown rows (the end
// of the architect's session, the issue's suspension and its linger close) are queued first, and a
// task-finished notice of the same issue after them, with its retry pending and its close not
// freed, beside a copy of it. The ordering rule (taskFinishedHoldsClose) holds a teardown row only
// behind a notice queued before it, or a copy of one, so neither row holds anything: the held-rows
// read shows no row waiting and each teardown row is claimed and run at once. The notice and its
// copy stay queued and are claimed at their retry. A rule that let any queued notice hold the
// teardown would keep the close waiting on a notice the close was never ordered behind.
func TestATaskFinishedNoticeQueuedAfterTheCloseHoldsNoneOfItsTeardown(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const issue = "LEGION-209"
	const taskFinished = `"kind":"task-finished","role":"architect","taskFinished":{"task":"a","generation":1,"ended":"done"}`
	must(t, store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		write := func(row OutboxRow) int64 {
			t.Helper()
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			return id
		}
		enqueue := func(payload OutboxPayload) int64 {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			return write(row)
		}
		claimAndFinish := func(name string, id int64, at time.Time, want bool) {
			t.Helper()
			row, got, err := records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if got != want {
				t.Errorf("claim %s row %d = %t, want %t", name, id, got, want)
			}
			if got {
				must(t, records.FinishLeasedOutbox(ctx, tx, id, row.LeaseToken))
			}
		}

		closing := []struct {
			name string
			id   int64
		}{
			{"architect end_session", enqueue(SuperviseRequest{Op: "end_session", Tree: issue, Role: claim.RoleArchitect, Generation: 1})},
			{"issue_suspend", enqueue(IssueSuspend{Tree: issue, Generation: 1, TreeGeneration: 1})},
			{"linger_close", enqueue(LingerClose{Generation: 1})},
		}
		notice := write(OutboxRow{Issue: issue, Kind: OutboxKindNotice, NextAt: now.Add(time.Hour), Payload: []byte(`{` + taskFinished + `}`)})
		resend := write(OutboxRow{Issue: issue, Kind: OutboxKindNotice, NextAt: now.Add(time.Hour),
			Payload: fmt.Appendf(nil, `{%s,"resend_of":%d,"resends":1}`, taskFinished, notice)})
		for _, row := range closing {
			if row.id > notice {
				t.Fatalf("%s row %d was queued after the notice %d, want every teardown row queued before it", row.name, row.id, notice)
			}
		}

		held, err := records.HeldRows(ctx, tx, "LEGION", issue, now)
		must(t, err)
		if len(held) != 0 {
			t.Errorf("held rows = %+v, want none: notice %d and its copy %d were queued after the teardown and hold none of it", held, notice, resend)
		}
		for _, row := range closing {
			claimAndFinish(row.name, row.id, now, true)
		}
		claimAndFinish("task-finished notice queued after the teardown, at its retry", notice, now.Add(time.Hour), true)
		claimAndFinish("copy of that notice, at its retry", resend, now.Add(time.Hour), true)
		return nil
	}))
}
