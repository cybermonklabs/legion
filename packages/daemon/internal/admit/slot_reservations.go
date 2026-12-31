package admit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type taskGrantChecksKey struct{}

// ErrTaskGrantCapacityHeld leaves the original reservation pending for the next admission pass.
var ErrTaskGrantCapacityHeld = errors.New("provider capacity holds admission")

// ReadTaskGrantChecks checks persisted reservations before an admission transaction opens.
func (a *Admission) ReadTaskGrantChecks(ctx context.Context, reservations []record.SlotReservation) (context.Context, error) {
	if a.taskGrantCurrent == nil || len(reservations) == 0 {
		return ctx, nil
	}
	checked := make(map[string]int64, len(reservations))
	advanced := make(map[string]int64)
	var changed []string
	for _, reservation := range reservations {
		if reservation.Project != a.project {
			continue
		}
		if a.ProviderCapacityHeld() {
			break
		}
		revision, err := a.taskGrantCurrent(ctx, reservation)
		if err != nil {
			if ctx.Err() != nil {
				return ctx, ctx.Err()
			}
			if errors.Is(err, ErrTaskGrantCapacityHeld) {
				break
			}
			a.log.Warn("could not check the Dispatch revision of a reserved slot", "issue", reservation.Issue, "error", err)
			continue
		}
		checked[reservation.ID] = revision
		if reservation.MoveToActive && revision > 0 {
			advanced[reservation.Issue] = revision
			changed = append(changed, reservation.Issue)
		}
	}
	if len(changed) != 0 {
		ctx = a.ReadTaskAdmission(ctx, changed)
		readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
		for key, revision := range advanced {
			read := readings[key]
			if read.currentForCheckedMove(revision) {
				// The keyed receipt proves the move. Only its own snapshot can take
				// eligibility from that receipt; a newer snapshot can carry a wait.
				read.facts.Eligible = read.revision == revision || read.facts.Eligible
				read.parent = read.boundParent
				readings[key] = read
			}
		}
	}
	return context.WithValue(ctx, taskGrantChecksKey{}, checked), nil
}

func (a *operation) projectCheckedPromotions(ctx context.Context, issues []record.Issue, pending slotReservations) ([]record.Issue, map[string]record.Issue) {
	checked, _ := ctx.Value(taskGrantChecksKey{}).(map[string]int64)
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	var moved map[string]record.Issue
	projected := issues
	for i, issue := range issues {
		reservation, held := pending[issue.Key]
		revision, read := checked[reservation.ID], readings[issue.Key]
		if !held || !reservation.MoveToActive || !inFlightStatus(issue.Status) ||
			issue.LastDispatchSeq > read.revision || !checkedGrantCurrent(reservation, revision, read) {
			continue
		}
		if moved == nil {
			moved = make(map[string]record.Issue)
			projected = slices.Clone(issues)
		}
		moved[issue.Key] = issue
		projected[i].Status = "todo"
	}
	return projected, moved
}

func (r taskAdmissionRead) currentForCheckedMove(revision int64) bool {
	return r.err == nil && r.canResumeInSlot &&
		(r.revision > revision || r.revision == revision && r.status == "in_progress")
}

func checkedGrantCurrent(reservation record.SlotReservation, revision int64, read taskAdmissionRead) bool {
	if revision <= 0 {
		return false
	}
	if reservation.MoveToActive {
		return read.currentForCheckedMove(revision) && read.facts.Eligible
	}
	return read.err == nil && read.revision == revision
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
	checked, _ := ctx.Value(taskGrantChecksKey{}).(map[string]int64)
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	refused := make(map[string]bool)
	for key, r := range before {
		if r.Project != a.project {
			continue
		}
		if _, kept := pending[key]; !kept {
			refused[key] = true
			continue
		}
		revision, known := checked[r.ID]
		observed := readings[key]
		refusedAtRead := !r.MoveToActive && (r.LocalRevision > revision || observed.err == nil && observed.revision > revision)
		if known && (revision == 0 || refusedAtRead) {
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
	if len(prefix) == len(line) {
		return prefix
	}
	kept := slices.Clone(prefix)
	for _, entry := range line[len(prefix):] {
		_, reserved := r[entry.Issue.Key]
		if reserved || entry.Kind == record.LineAnswered && entry.Holds {
			kept = append(kept, entry)
		}
	}
	return kept
}

func (a *Admission) reserveTreeHold(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.SlotPassedReason, error) {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return "", fmt.Errorf("read admission lifecycle of %s: %w", issue.Key, err)
	}
	lifecycle, _, err := a.store.TreeLifecycle(ctx, tx, project, issue.Tree)
	if err != nil {
		return "", err
	}
	switch {
	case lifecycle.CleanupStarted && lifecycle.CleanupConfirmedAt.IsZero():
		return record.PassedTreeCleanup, nil
	case lifecycle.HeldByOperator():
		return record.PassedOperatorTree, nil
	default:
		return "", nil
	}
}
