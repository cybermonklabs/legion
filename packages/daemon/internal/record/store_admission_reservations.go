package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// SlotReservation occupies capacity while Dispatch checks the recorded revision.
type SlotReservation struct {
	Slot
	ID            string
	Project       string
	Revision      int64
	LocalRevision int64
	MoveToActive  bool
}

func (s *Postgres) SlotReservations(ctx context.Context, tx pgx.Tx) ([]SlotReservation, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select r.id::text, i.project, r.issue, r.slot_index, r.reserved_at,
		r.dispatch_revision, i.last_dispatch_seq, r.move_to_active
		from admission_slot_reservations r join issues i on i.key = r.issue order by r.slot_index`)
	if err != nil {
		return nil, fmt.Errorf("read admission slot reservations: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SlotReservation, error) {
		var r SlotReservation
		err := row.Scan(&r.ID, &r.Project, &r.Issue, &r.Index, &r.AdmittedAt, &r.Revision, &r.LocalRevision, &r.MoveToActive)
		return r, err
	})
}

func (s *Postgres) ReserveAdmissionSlot(ctx context.Context, tx pgx.Tx, issue Issue, slot Slot, revision int64, moveToActive bool) (SlotReservation, error) {
	r := SlotReservation{Slot: slot, Project: issue.Project, Revision: revision, LocalRevision: issue.LastDispatchSeq, MoveToActive: moveToActive}
	err := tx.QueryRow(ctx, `insert into admission_slot_reservations
		(issue, tree, generation, dispatch_revision, move_to_active, slot_index, reserved_at)
		values ($1, $2, $3, $4, $5, $6, $7) returning id::text, reserved_at`,
		issue.Key, issue.Tree, int64(issue.Generation), revision, moveToActive, slot.Index, slot.AdmittedAt).Scan(&r.ID, &r.AdmittedAt)
	if err != nil {
		return SlotReservation{}, fmt.Errorf("reserve admission slot for %s: %w", issue.Key, err)
	}
	noteRecordWrite(ctx)
	return r, nil
}

func (s *Postgres) ReleaseAdmissionReservation(ctx context.Context, tx pgx.Tx, r SlotReservation) error {
	tag, err := tx.Exec(ctx, `delete from admission_slot_reservations where issue = $1 and id = $2::uuid`, r.Issue, r.ID)
	if err != nil {
		return fmt.Errorf("release admission reservation for %s: %w", r.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) AdmissionReservationMaySend(ctx context.Context, tx pgx.Tx, r SlotReservation) (bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	var pending bool
	err := tx.QueryRow(ctx, `select exists (select 1 from admission_slot_reservations
		where issue = $1 and id = $2::uuid and not refused)`, r.Issue, r.ID).Scan(&pending)
	return pending, err
}

func (s *Postgres) RefuseAdmissionReservation(ctx context.Context, tx pgx.Tx, r SlotReservation) error {
	tag, err := tx.Exec(ctx, `update admission_slot_reservations set refused = true
		where issue = $1 and id = $2::uuid and not refused`, r.Issue, r.ID)
	if err != nil {
		return fmt.Errorf("refuse admission reservation for %s: %w", r.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ReleaseStaleAdmissionReservations(ctx context.Context, tx pgx.Tx, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `delete from admission_slot_reservations r using issues i
		where r.issue = i.key and i.project = $1 and (
			r.tree <> i.tree or r.generation <> i.generation or (not r.move_to_active and i.last_dispatch_seq > r.dispatch_revision) or
			i.status = any($2) or i.stopped_by <> '' or
			exists (select 1 from slots where slots.issue = i.key))`, project, OutOfWorkflowStatuses)
	if err != nil {
		return fmt.Errorf("release stale admission reservations for %s: %w", project, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
