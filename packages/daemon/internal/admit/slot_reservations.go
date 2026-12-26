package admit

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type taskGrantChecksKey struct{}

// ReadTaskGrantChecks checks persisted reservations before an admission transaction opens.
func (a *Admission) ReadTaskGrantChecks(ctx context.Context, reservations []record.SlotReservation) (context.Context, error) {
	if a.taskGrantCurrent == nil || len(reservations) == 0 {
		return ctx, nil
	}
	checked := make(map[string]bool, len(reservations))
	for _, reservation := range reservations {
		if reservation.Project != a.project {
			continue
		}
		current, err := a.taskGrantCurrent(ctx, reservation.Issue, reservation.Revision)
		if err != nil {
			return ctx, fmt.Errorf("check the Dispatch revision before granting the reserved slot to %s: %w", reservation.Issue, err)
		}
		checked[reservation.ID] = current
	}
	return context.WithValue(ctx, taskGrantChecksKey{}, checked), nil
}

type slotReservations map[string]record.SlotReservation

func (r slotReservations) withSlots(slots []record.Slot) []record.Slot {
	capacity := make([]record.Slot, 0, len(slots)+len(r))
	capacity = append(capacity, slots...)
	for reservation := range maps.Values(r) {
		capacity = append(capacity, reservation.Slot)
	}
	return capacity
}

func (a *Admission) readSlotReservations(ctx context.Context, tx pgx.Tx) (slotReservations, error) {
	rows, err := a.store.SlotReservations(ctx, tx)
	if err != nil {
		return nil, err
	}
	pending := make(slotReservations, len(rows))
	for _, r := range rows {
		pending[r.Issue] = r
	}
	return pending, nil
}

func (a *operation) settleSlotReservations(ctx context.Context, tx pgx.Tx) (slotReservations, map[string]bool, error) {
	before, err := a.readSlotReservations(ctx, tx)
	if err != nil || len(before) == 0 {
		return before, nil, err
	}
	if err := a.store.ReleaseStaleAdmissionReservations(ctx, tx, a.project); err != nil {
		return nil, nil, err
	}
	pending, err := a.readSlotReservations(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	checked, _ := ctx.Value(taskGrantChecksKey{}).(map[string]bool)
	refused := make(map[string]bool)
	for key, r := range before {
		if r.Project != a.project {
			continue
		}
		if _, kept := pending[key]; !kept {
			refused[key] = true
			continue
		}
		if current, known := checked[r.ID]; known && !current {
			if err := a.store.ReleaseAdmissionReservation(ctx, tx, r); err != nil {
				return nil, nil, err
			}
			delete(pending, key)
			refused[key] = true
			a.readTaskAfterCommit(ctx, key)
		}
	}
	return pending, refused, nil
}

func (r slotReservations) rankedPrefix(line []record.LineEntry, ranked int) []record.LineEntry {
	prefix := rankedAdmissionPrefix(line, ranked)
	if len(r) == 0 || len(prefix) == len(line) {
		return prefix
	}
	kept := slices.Clone(prefix)
	for _, entry := range line[len(prefix):] {
		if _, reserved := r[entry.Issue.Key]; reserved {
			kept = append(kept, entry)
		}
	}
	return kept
}
