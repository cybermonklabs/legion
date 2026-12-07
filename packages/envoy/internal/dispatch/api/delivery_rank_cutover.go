package api

// delivery_rank_cutover.go is INFRA-6648's cutover: the one moment from which Dispatch ranks every
// issue by one board order across projects (deliveryrank) and a process of the release before
// (INFRA-7240), which ranks each project by its projects.rank_order setting, answers no decision.
// That release refuses to rank a project whose value it does not know (its
// deliveryrank.ParseSetting), so the cutover stores such a value, one_board_order, in every
// project's row and makes it the column's default, which every project created after it takes,
// whichever release creates it. Nothing of this release reads the column; the release after it
// drops the column.
//
// The startup announcer runs it (startup.Deps.Agreed) in the transaction in which it finds every
// live server process serving its own stamped commit, so the cutover waits for the last live
// process of the release before to go, and commits with that agreement or not at all. Each later
// agreement, a restart or a later build of this release, finds it made and does nothing; after a
// rollback that ran 20261206234136_project_rank_order_one_board_order.down.sql, the next agreement
// on a build of this release makes it again.

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryRankCutoverMade reads whether the cutover is made: the column's default is
// one_board_order and no row holds another value or none.
const deliveryRankCutoverMade = `
	select coalesce((
			select pg_get_expr(d.adbin, d.adrelid) = '''one_board_order''::text'
			from pg_attrdef d
			join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			where d.adrelid = 'projects'::regclass and a.attname = 'rank_order'), false)
		and not exists (select from projects where rank_order is distinct from 'one_board_order')`

// deliveryRankCutoverLockWait bounds each lock the cutover waits for: the owner locks of the
// projects it appends events for, and the table lock its default takes, behind which every read of
// projects queues while it waits. It is below Postgres's deadlock_timeout (1 s), so in a lock cycle
// with a request the cutover gives up first, and the announcer's next pass tries it again.
const deliveryRankCutoverLockWait = "500ms"

// DeliveryRankCutover answers the hook the startup announcer runs in its transaction each time it
// finds the fleet agreeing on this process's own build (startup.Deps.Agreed). deps needs Store and
// Events.
//
// The hook does nothing when the cutover is made (deliveryRankCutoverMade). Otherwise, holding a
// bound on each lock wait (deliveryRankCutoverLockWait), it takes the owner lock of every project
// that has a Legion setting (legion_settings) in one events.Broker.LockOwners call, before the
// table lock, as every writer of several owners does; sets the column's default to
// one_board_order, whose ACCESS EXCLUSIVE lock waits for every project insert in flight and holds
// back the next until the transaction commits; stores one_board_order in every row that holds
// another value or none; and appends one project.updated to each of those projects, as Dispatch's
// system actor deliveryrank.CutoverActor, with the project as loadProject reads it, which moves the
// project's last_seq. A daemon of the release before discards a decision it read before the
// cutover once it hears that event, since the decision's read set holds an earlier sequence of the
// project. The hook answers the publish of those events, for the announcer to run once the
// transaction has committed.
func DeliveryRankCutover(deps Deps) func(ctx context.Context, tx pgx.Tx) (func(), error) {
	s := &server{deps: deps}
	return s.cutDeliveryRankOver
}

func (s *server) cutDeliveryRankOver(ctx context.Context, tx pgx.Tx) (func(), error) {
	var made bool
	if err := tx.QueryRow(ctx, deliveryRankCutoverMade).Scan(&made); err != nil {
		return nil, fmt.Errorf("read whether the delivery rank cutover is made: %w", err)
	}
	if made {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, deliveryRankCutoverLockWait); err != nil {
		return nil, fmt.Errorf("bound the delivery rank cutover's lock waits: %w", err)
	}
	rows, err := tx.Query(ctx, `select project from legion_settings order by project`)
	if err != nil {
		return nil, fmt.Errorf("read the projects that have a Legion setting: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects that have a Legion setting: %w", err)
	}
	owners := make([]model.Event, len(projects))
	for i, key := range projects {
		owners[i] = projectOwner(key).event("project.updated", deliveryrank.CutoverActor, nil)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock the projects that have a Legion setting: %w", err)
	}
	if _, err := tx.Exec(ctx, `alter table projects alter column rank_order set default 'one_board_order'`); err != nil {
		return nil, fmt.Errorf("make one_board_order the default of projects.rank_order: %w", err)
	}
	stored, err := tx.Exec(ctx, `update projects set rank_order = 'one_board_order' where rank_order is distinct from 'one_board_order'`)
	if err != nil {
		return nil, fmt.Errorf("store one_board_order in every project: %w", err)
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
			"rows", stored.RowsAffected(), "events", len(appended))
		s.publish(ctx, appended...)
	}, nil
}
