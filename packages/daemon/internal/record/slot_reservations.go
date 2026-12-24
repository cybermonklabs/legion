package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type SlotRoute string

const (
	SlotGrant      SlotRoute = "grant"
	SlotStatusOnly SlotRoute = "status_only"
)

type SlotState string

const (
	SlotPending   SlotState = "pending"
	SlotCommitted SlotState = "committed"
)

type SlotReservation struct {
	Project, Issue, ID string
	RequestID          *string
	RunEpoch           int64
	Route              SlotRoute
	State              SlotState
	ReservedAt         time.Time
	Index              int
	GrantRevision      *int64
	Experiment         *SlotExperiment
}

type SlotExperiment struct {
	ID    string
	Group int
}

const slotReservationColumns = `project, issue, reservation_id::text, request_id::text,
	run_epoch, route, state, reserved_at, slot_index, grant_revision, experiment_id, experiment_group`

func readSlotReservation(row pgx.Row) (SlotReservation, error) {
	var r SlotReservation
	var experiment *string
	var group *int
	err := row.Scan(&r.Project, &r.Issue, &r.ID, &r.RequestID, &r.RunEpoch, &r.Route, &r.State,
		&r.ReservedAt, &r.Index, &r.GrantRevision, &experiment, &group)
	if err != nil {
		return SlotReservation{}, err
	}
	if experiment != nil {
		r.Experiment = &SlotExperiment{ID: *experiment, Group: *group}
	}
	r.ReservedAt = r.ReservedAt.UTC()
	return r, nil
}

func (s *Postgres) SlotReservations(ctx context.Context, tx pgx.Tx, project string) ([]SlotReservation, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+slotReservationColumns+` from slot_reservations
		where project = $1 order by slot_index`, project)
	if err != nil {
		return nil, fmt.Errorf("read slot reservations for %s: %w", project, err)
	}
	reservations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SlotReservation, error) {
		return readSlotReservation(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read slot reservations for %s: %w", project, err)
	}
	return reservations, nil
}

func ReserveSlot(ctx context.Context, tx pgx.Tx, r SlotReservation, cap int) (SlotReservation, bool, error) {
	if err := treelock.Take(ctx, tx, treelock.Exclusive()); err != nil {
		return SlotReservation{}, false, err
	}
	if treelock.HeldOf(ctx).Project() != r.Project {
		return SlotReservation{}, false, fmt.Errorf("reserve slot for %s outside its project barrier", r.Issue)
	}
	var experimentID *string
	var group *int
	if r.Experiment != nil {
		experimentID, group = &r.Experiment.ID, &r.Experiment.Group
	}
	reserved, err := readSlotReservation(tx.QueryRow(ctx, `with used as materialized (
		select slot_index from slot_reservations where project = $1
	), held as (select count(*)::integer as n from used)
	insert into slot_reservations (project, issue, reservation_id, request_id, run_epoch, route,
		state, reserved_at, slot_index, experiment_id, experiment_group)
	select $1, $2, $3, $4, $5, $6, case when $6 = 'grant' then 'pending' else 'committed' end,
		$7, candidate, $9, $10
	from held cross join lateral generate_series(0, held.n) as slots(candidate)
	where held.n < $8 and not exists (select 1 from used where slot_index = candidate)
	order by candidate limit 1
	on conflict (issue) do nothing returning `+slotReservationColumns,
		r.Project, r.Issue, r.ID, r.RequestID, r.RunEpoch, r.Route, r.ReservedAt, cap, experimentID, group))
	if errors.Is(err, pgx.ErrNoRows) {
		return SlotReservation{}, false, nil
	}
	if err != nil {
		return SlotReservation{}, false, fmt.Errorf("reserve slot for %s: %w", r.Issue, err)
	}
	noteRecordWrite(ctx)
	return reserved, true, nil
}

const slotReservationIdentity = `project = $1 and issue = $2 and reservation_id = $3 and run_epoch = $4`
const pendingGrantIdentity = slotReservationIdentity + ` and request_id = $5 and route = 'grant' and state = 'pending'`

func CommitSlotGrant(ctx context.Context, tx pgx.Tx, r SlotReservation, revision int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update slot_reservations set state = 'committed', grant_revision = $6
		where `+pendingGrantIdentity, r.Project, r.Issue, r.ID, r.RunEpoch, r.RequestID, revision)
	if err != nil {
		return false, fmt.Errorf("commit slot grant for %s: %w", r.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}

func RefuseSlotGrant(ctx context.Context, tx pgx.Tx, r SlotReservation) (bool, error) {
	tag, err := tx.Exec(ctx, `delete from slot_reservations where `+pendingGrantIdentity,
		r.Project, r.Issue, r.ID, r.RunEpoch, r.RequestID)
	if err != nil {
		return false, fmt.Errorf("refuse slot grant for %s: %w", r.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}

func ReleaseSlotReservation(ctx context.Context, tx pgx.Tx, r SlotReservation) (bool, error) {
	tag, err := tx.Exec(ctx, `delete from slot_reservations where `+slotReservationIdentity,
		r.Project, r.Issue, r.ID, r.RunEpoch)
	if err != nil {
		return false, fmt.Errorf("release slot reservation for %s: %w", r.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}
