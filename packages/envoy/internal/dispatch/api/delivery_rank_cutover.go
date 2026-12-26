package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deliveryRankCutoverMade = `
	select coalesce((
			select pg_get_expr(d.adbin, d.adrelid) = '''one_board_order''::text'
			from pg_attrdef d
			join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'), false)
		and not exists (select from project_rank_orders where rank_order is distinct from 'one_board_order')
		and not exists (select from projects p where not exists (select from project_rank_orders r where r.project_key = p.key))`

const deliveryRankCutoverAdmitted = `
	select coalesce(bool_and(pg_get_constraintdef(c.oid) like '%''one_board_order''%'), true)
	from pg_constraint c
	where c.conrelid = 'project_rank_orders'::regclass and c.contype = 'c'`

const deliveryRankCutoverMigration = 20261207062052

var errDeliveryRankCutoverRefused = errors.New("the check of project_rank_orders.rank_order admits no one_board_order, as the rollback script of 20261207062052 leaves it: no delivery rank cutover until the fleet has agreed on another build, the release before's")

const deliveryRankCutoverLockWait = "500ms"

func DeliveryRankCutover(deps Deps, commit string) func(ctx context.Context, tx pgx.Tx) (func(), error) {
	s := &server{deps: deps}
	return func(ctx context.Context, tx pgx.Tx) (func(), error) { return s.cutDeliveryRankOver(ctx, tx, commit) }
}

func (s *server) cutDeliveryRankOver(ctx context.Context, tx pgx.Tx, commit string) (committed func(), err error) {
	var made bool
	if err := tx.QueryRow(ctx, deliveryRankCutoverMade).Scan(&made); err != nil {
		return nil, fmt.Errorf("read whether the delivery rank cutover is made: %w", err)
	}
	if made {
		return nil, nil
	}
	var previous string
	bound := &pgx.Batch{}
	bound.Queue(`select current_setting('lock_timeout')`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&previous)
	})
	bound.Queue(`select set_config('lock_timeout', $1, true)`, deliveryRankCutoverLockWait)
	if err := tx.SendBatch(ctx, bound).Close(); err != nil {
		return nil, fmt.Errorf("bound the delivery rank cutover's lock waits: %w", err)
	}
	defer func() {
		if err != nil {
			return
		}
		if _, restore := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, previous); restore != nil {
			committed, err = nil, fmt.Errorf("restore lock_timeout after the delivery rank cutover: %w", restore)
		}
	}()
	rows, err := tx.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, fmt.Errorf("read the projects whose owners the cutover locks: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects whose owners the cutover locks: %w", err)
	}
	owners := make([]model.Event, len(projects))
	for i, key := range projects {
		owners[i] = projectOwner(key).event("project.updated", model.DeliveryRankCutoverActor, nil)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock every project: %w", err)
	}
	if _, err := tx.Exec(ctx, `alter table project_rank_orders alter column rank_order set default 'one_board_order'`); err != nil {
		return nil, fmt.Errorf("make one_board_order the default of project_rank_orders.rank_order: %w", err)
	}
	var admitted bool
	if err := tx.QueryRow(ctx, deliveryRankCutoverAdmitted).Scan(&admitted); err != nil {
		return nil, fmt.Errorf("read whether project_rank_orders.rank_order admits one_board_order: %w", err)
	}
	if !admitted {
		if err := widenAfterRollback(ctx, tx, commit); err != nil {
			return nil, err
		}
	}
	rows, err = tx.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, fmt.Errorf("reread every project under the lock of project_rank_orders: %w", err)
	}
	current, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reread every project under the lock of project_rank_orders: %w", err)
	}
	if !slices.Equal(projects, current) {
		return nil, errors.New("projects changed while the delivery rank cutover waited")
	}
	stored, err := tx.Exec(ctx, `update project_rank_orders set rank_order = 'one_board_order' where rank_order is distinct from 'one_board_order'`)
	if err != nil {
		return nil, fmt.Errorf("store one_board_order in every row of project_rank_orders: %w", err)
	}
	inserted, err := tx.Exec(ctx, `
		insert into project_rank_orders (project_key, rank_order)
		select p.key, 'one_board_order' from projects p
		where p.key = any($1) and not exists (select from project_rank_orders r where r.project_key = p.key)`, projects)
	if err != nil {
		return nil, fmt.Errorf("insert one_board_order for each project with no row of project_rank_orders: %w", err)
	}
	for i := range owners {
		project, err := s.loadProject(ctx, tx, projects[i])
		if err != nil {
			return nil, fmt.Errorf("read project %s for its project.updated: %w", projects[i], err)
		}
		owners[i].Payload = project
	}
	appended := make([]model.Event, 0, len(owners))
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, event := range owners {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { appended = append(appended, written) }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("append the project.updated events of the delivery rank cutover: %w", err)
	}
	return func() {
		slog.Info("dispatch: made the delivery rank cutover: one board order across projects",
			"stored", stored.RowsAffected(), "inserted", inserted.RowsAffected(), "events", len(appended))
		s.publish(ctx, appended...)
	}, nil
}

func widenAfterRollback(ctx context.Context, tx pgx.Tx, commit string) error {
	var latest *string
	if err := tx.QueryRow(ctx, `select (select commit from server_build_announcements order by seq desc limit 1)`).Scan(&latest); err != nil {
		return fmt.Errorf("read the fleet's latest announced build: %w", err)
	}
	if latest == nil || *latest == commit {
		return errDeliveryRankCutoverRefused
	}
	widening, err := store.MigrationText(deliveryRankCutoverMigration)
	if err != nil {
		return fmt.Errorf("read the widening of project_rank_orders.rank_order: %w", err)
	}
	if _, err := tx.Exec(ctx, widening); err != nil {
		return fmt.Errorf("widen project_rank_orders.rank_order again after a rollback: %w", err)
	}
	slog.Info("dispatch: the delivery rank rollback is over; widened the check of project_rank_orders.rank_order again",
		"announced", *latest, "commit", commit)
	return nil
}
