package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestStateServesDurableReservations(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	r.pool.UseProject("LEGION")
	r.serveState(t, source{admissionCap: 2, now: func() time.Time { return observedAt }})
	read := func() api.State {
		t.Helper()
		var state api.State
		if err := json.Unmarshal(r.getState(t), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if empty := read(); empty.Admission.Active == nil || len(empty.Admission.Active) != 0 ||
		empty.Admission.Reservations == nil || len(empty.Admission.Reservations) != 0 {
		t.Fatalf("empty active and reservations must be readable empty arrays: %+v", empty.Admission)
	}
	at := observedAt.Add(-time.Hour)
	status := record.SlotReservation{Issue: "LEGION-101", Project: "LEGION", ID: "00000000-0000-4000-8000-000000000001",
		Route: record.SlotStatusOnly, RunEpoch: 7, ReservedAt: at, Experiment: &record.SlotExperiment{ID: "workflow", Group: 2}}
	grant := record.SlotReservation{Issue: "LEGION-102", Project: "LEGION", ID: "00000000-0000-4000-8000-000000000002",
		RequestID: new("00000000-0000-4000-8000-000000000003"), Route: record.SlotGrant, RunEpoch: 5, ReservedAt: at.Add(time.Minute)}
	transact := func(fn func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.TransactScoped(t.Context(), r.pool, "test slot reservations", treelock.Exclusive(), fn); err != nil {
			t.Fatal(err)
		}
	}
	transact(func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range []record.SlotReservation{status, grant} {
			if _, reserved, err := record.ReserveSlot(ctx, tx, row, 2); err != nil || !reserved {
				return fmt.Errorf("reserve %s: held %t, error %v", row.Issue, reserved, err)
			}
		}
		other := record.SlotReservation{Issue: "LEGION-103", Project: "LEGION", ID: "00000000-0000-4000-8000-000000000004",
			Route: record.SlotStatusOnly, RunEpoch: 6, ReservedAt: observedAt}
		if _, reserved, err := record.ReserveSlot(ctx, tx, other, 2); err != nil || reserved {
			return fmt.Errorf("pending grant did not consume the second slot: held %t, error %v", reserved, err)
		}
		rows, err := record.NewStore().SlotReservations(ctx, tx, "LEGION")
		if err != nil || len(rows) != 2 || rows[0].Experiment == nil || *rows[0].Experiment != *status.Experiment {
			return fmt.Errorf("the record lost the chosen assignment: rows %+v, error %v", rows, err)
		}
		return nil
	})
	pending := read()
	if !slices.Equal(pending.Admission.Active, []string{status.Issue}) || pending.Issues[grant.Issue].Slot != nil ||
		len(pending.Admission.Reservations) != 2 || pending.Admission.Reservations[1].State != record.SlotPending {
		t.Fatalf("pending grant not shown separately from the committed holder: %+v", pending.Admission)
	}
	if slot := pending.Issues[status.Issue].Slot; slot == nil || slot.Index != 0 || !slot.AdmittedAt.Equal(at) {
		t.Fatalf("legacy slot did not keep the reservation time and index: %+v", slot)
	}
	transact(func(ctx context.Context, tx pgx.Tx) error {
		stale := grant
		stale.RunEpoch--
		if done, err := record.CommitSlotGrant(ctx, tx, stale, 20); err != nil || done {
			return fmt.Errorf("stale grant settled: %t, %v", done, err)
		}
		if done, err := record.CommitSlotGrant(ctx, tx, grant, 21); err != nil || !done {
			return fmt.Errorf("current grant did not settle: %t, %v", done, err)
		}
		if done, err := record.RefuseSlotGrant(ctx, tx, grant); err != nil || done {
			return fmt.Errorf("a late refusal released a committed grant: %t, %v", done, err)
		}
		return nil
	})
	committed := read()
	if !slices.Equal(committed.Admission.Active, []string{status.Issue, grant.Issue}) {
		t.Fatalf("committed grant is missing from admission.active: %v", committed.Admission.Active)
	}
	if slot := committed.Issues[grant.Issue].Slot; slot == nil || slot.Index != 1 || !slot.AdmittedAt.Equal(grant.ReservedAt) {
		t.Fatalf("grant settlement changed the slot index or time: %+v", slot)
	}
	transact(func(ctx context.Context, tx pgx.Tx) error {
		if held, err := record.ReleaseSlotReservation(ctx, tx, status); err != nil || !held {
			return fmt.Errorf("release the stopped status-only holder: %t, %v", held, err)
		}
		replacement := status
		replacement.Route = record.SlotGrant
		replacement.RunEpoch++
		replacement.ID = "00000000-0000-4000-8000-000000000005"
		replacement.RequestID = new("00000000-0000-4000-8000-000000000006")
		if row, held, err := record.ReserveSlot(ctx, tx, replacement, 2); err != nil || !held || row.Index != 0 {
			return fmt.Errorf("reuse the freed index: row %+v, held %t, error %v", row, held, err)
		}
		if held, err := record.ReleaseSlotReservation(ctx, tx, status); err != nil || held {
			return fmt.Errorf("the previous run released the replacement: %t, %v", held, err)
		}
		if refused, err := record.RefuseSlotGrant(ctx, tx, replacement); err != nil || !refused {
			return fmt.Errorf("refuse the pending replacement: %t, %v", refused, err)
		}
		return nil
	})
	if last := read(); !slices.Equal(last.Admission.Active, []string{grant.Issue}) || len(last.Admission.Reservations) != 1 {
		t.Fatalf("the stop or pending refusal changed the other holder: %+v", last.Admission)
	}
}
