package record_test

import (
	"context"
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
	now := time.Now().UTC()
	const issue = "LEGION-208"
	err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		notice, err := records.EnqueueID(ctx, tx, OutboxRow{Issue: issue, Kind: OutboxKindNotice, NextAt: now.Add(time.Hour),
			Payload: []byte(`{"kind":"task-finished","role":"architect","taskFinished":{"task":"a","generation":1,"ended":"done"}}`)})
		must(t, err)
		enqueue := func(payload OutboxPayload) int64 {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			return id
		}
		worker := enqueue(SuperviseRequest{Op: "suspend", Tree: issue, Role: claim.RolePlanner, Generation: 1})
		start := enqueue(SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1})
		architect := enqueue(SuperviseRequest{Op: "suspend", Tree: issue, Role: claim.RoleArchitect, Generation: 1})
		pod := enqueue(IssueSuspend{Tree: issue, Generation: 1, TreeGeneration: 1})
		linger := enqueue(LingerClose{Generation: 1})

		checkHeld := func(notice int64) {
			t.Helper()
			held, err := records.HeldRows(ctx, tx, "LEGION", issue, now)
			must(t, err)
			want := []int64{architect, pod, linger}
			if len(held) != len(want) {
				t.Fatalf("held rows = %+v, want rows %v waiting for notice %d", held, want, notice)
			}
			for i, id := range want {
				if held[i].ID != id || held[i].WaitsOn != notice {
					t.Errorf("held row %d = %+v, want row %d waiting for notice %d", i, held[i], id, notice)
				}
			}
		}
		checkHeld(notice)
		claimRow := func(id int64, want bool) {
			t.Helper()
			row, got, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
			must(t, err)
			if got != want {
				t.Errorf("claim row %d = %t, want %t", id, got, want)
			}
			if got {
				must(t, records.FinishOutbox(ctx, tx, id, row.LeaseToken))
			}
		}
		claimRow(worker, true)
		claimRow(start, true)
		claimRow(architect, false)
		claimRow(pod, false)
		claimRow(linger, false)
		row, ok, err := records.ClaimRow(ctx, tx, notice, now.Add(time.Hour), time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("the task-finished notice was not claimable at its retry")
		}
		must(t, records.FinishOutbox(ctx, tx, notice, row.LeaseToken))
		resend := enqueue(Notice{Kind: TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task a is done.",
			TaskFinished: &NoticeTaskFinished{Task: "a", Generation: 1, Ended: "done"}, ResendOf: notice, Resends: 1})
		claimRow(architect, false)
		claimRow(pod, false)
		claimRow(linger, false)
		checkHeld(resend)
		claimRow(resend, true)
		claimRow(architect, true)
		claimRow(pod, true)
		claimRow(linger, true)
		return nil
	})
	must(t, err)
}
