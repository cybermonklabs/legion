package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// A daemon that stops after Dispatch granted the admission and before its architect's claim row exists
// starts again with nothing of the first admission but what it stored: the restarted admission asks
// Dispatch again under the one reservation it stored, and writes one slot and one start of the architect.
func TestAnAdmissionCrashAfterTheGrantGivesOneArchitectAndNoSecondGrant(t *testing.T) {
	const key = "LEGION-907"
	pool := migratedPool(t)
	seedWaiting(t, pool, key, "A")
	seedNoRankRoute(t, pool)
	ctx := t.Context()
	var granted []string
	advanced := false
	restart := func() *Admission {
		admission := quiet(t, 1)
		admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
			view := dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 1, Status: "todo",
				Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}
			if advanced {
				view.Revision, view.Status = 2, "in_progress"
			}
			return view, nil
		}, func(string) {})
		admission.UseTaskGrantFence(func(_ context.Context, r record.SlotReservation) (int64, error) {
			granted = append(granted, r.ID)
			advanced = true
			return 2, nil
		})
		return admission
	}
	pass := func(admission *Admission) {
		t.Helper()
		read := admission.ReadTaskAdmission(ctx, []string{key})
		pending, err := store.ReadOnly(ctx, pool, "read pending admission slots", record.NewStore().SlotReservations)
		if err != nil {
			t.Fatal(err)
		}
		checked, err := admission.ReadTaskGrantChecks(read, pending)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.TransactAdmission(checked, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	architectStarts := func() int {
		t.Helper()
		var starts int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2
			and payload->>'op' = 'start' and payload->>'role' = 'architect'`, key, string(record.OutboxKindSupervise)).Scan(&starts); err != nil {
			t.Fatal(err)
		}
		return starts
	}

	pass(restart())
	first, err := store.ReadOnly(ctx, pool, "read pending admission slots", record.NewStore().SlotReservations)
	if err != nil || len(first) != 1 {
		t.Fatalf("the first pass stored the reservations %+v (%v), want one", first, err)
	}
	if _, err := restart().ReadTaskGrantChecks(ctx, first); err != nil || len(granted) != 1 {
		t.Fatalf("Dispatch was asked %d times (%v), want once before the crash", len(granted), err)
	}

	pass(restart())
	pass(restart())

	if architectStarts() != 1 {
		t.Fatalf("%d starts of the architect were queued, want one", architectStarts())
	}
	assertSlots(t, pool, []record.Slot{first[0].Slot})
	for _, id := range granted {
		if id != first[0].ID {
			t.Fatalf("Dispatch was asked under the reservations %v, want only %s: a second key is a second grant", granted, first[0].ID)
		}
	}
}
