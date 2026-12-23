package api

// delivery_rank_cutover.go is the delivery-rank cutover: the one moment from which Dispatch ranks
// every issue by one board order across projects (deliveryrank) and a process of the release
// before this one, which ranks each project by its row of project_rank_orders, answers no
// decision. That release refuses to rank a project whose value it does not know, so the cutover
// stores such a value, one_board_order, in every project's row, inserts a row holding it for each
// project that has none, and makes it the column's default, which the row of every project
// created after it takes, whichever release creates it: each create of either release inserts its
// project's row naming only project_key. This release reads the table in the cutover's check
// (deliveryRankCutoverMade) at each announcer pass that finds the fleet agreeing on its build, and
// writes a row at each project create, so the table's drop ships no earlier than the release after
// the one that stops reading and writing it.
//
// The startup announcer runs it (startup.Deps.Agreed) in the transaction in which it finds every
// live server process serving its own stamped commit, so the cutover waits for the last live
// process of the release before to go, and commits with that agreement or not at all. Each later
// agreement, a restart or a later build of this release, finds it made and does nothing. A
// rollback that ran 20261207062052_project_rank_orders_one_board_order.down.sql holds across
// restarts: the script narrows the check and keeps the migration's version row, so a boot applies
// nothing, and the cutover refuses while the fleet's latest announced agreement is on this build.
// Once another build has been announced, the release before's in a rollback, the next agreement on
// a build of this release widens the check again and makes the cutover again.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryRankCutoverMade reads whether the cutover is made: the column's default is
// one_board_order, no row holds another value or none, and no project lacks a row.
const deliveryRankCutoverMade = `
	select coalesce((
			select pg_get_expr(d.adbin, d.adrelid) = '''one_board_order''::text'
			from pg_attrdef d
			join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'), false)
		and not exists (select from project_rank_orders where rank_order is distinct from 'one_board_order')
		and not exists (select from projects p where not exists (select from project_rank_orders r where r.project_key = p.key))`

// deliveryRankCutoverAdmitted reads from the catalogue whether the check of
// project_rank_orders.rank_order admits one_board_order: every check constraint of the table names
// the value, as the widening (deliveryRankCutoverMigration) writes it and the narrowed check its
// rollback script puts back does not. A table with no check admits it.
const deliveryRankCutoverAdmitted = `
	select coalesce(bool_and(pg_get_constraintdef(c.oid) like '%''one_board_order''%'), true)
	from pg_constraint c
	where c.conrelid = 'project_rank_orders'::regclass and c.contype = 'c'`

// deliveryRankCutoverMigration is the version of the migration that widens that check, whose
// rollback script narrows it again and keeps the version recorded, so no boot applies it again:
// the cutover applies its text itself once the rollback is over.
const deliveryRankCutoverMigration = 20261207062052

// errDeliveryRankCutoverRefused is the cutover's answer while the table's check admits no
// one_board_order and the fleet's latest announced agreement is on this build or there is none:
// after the rollback script of deliveryRankCutoverMigration, until the fleet has agreed on another
// build, the release before's.
var errDeliveryRankCutoverRefused = errors.New("the check of project_rank_orders.rank_order admits no one_board_order, as the rollback script of 20261207062052 leaves it: no delivery rank cutover until the fleet has agreed on another build, the release before's")

// deliveryRankCutoverLockWait bounds each lock the cutover waits for: the table lock its default
// takes, behind which every project create queues while it waits, and then the owner lock of every
// project, each of which it appends an event for. It is below Postgres's deadlock_timeout (1 s), so
// in a lock cycle with a request the cutover gives up first, and the announcer's next pass tries it
// again.
const deliveryRankCutoverLockWait = "500ms"

// DeliveryRankCutover answers the hook the startup announcer runs in its transaction each time it
// finds the fleet agreeing on this process's own build, commit (startup.Deps.Agreed, whose Commit
// it is). deps needs Store and Events.
//
// The hook does nothing when the cutover is made (deliveryRankCutoverMade). Otherwise, holding a
// bound on each lock wait (deliveryRankCutoverLockWait), its first write sets the default of
// project_rank_orders.rank_order to one_board_order: that ACCESS EXCLUSIVE lock of the small table
// waits for every project create in flight, which has inserted its project's row there, and holds
// back the row of the next until the transaction commits, so the statements after it see every
// project created before it, and every project created after it takes the default. Holding that
// lock, it reads the table's check from the catalogue (deliveryRankCutoverAdmitted), which no
// rollback script can narrow while the lock is held. Where the check admits no one_board_order, a
// rollback holds while the fleet's latest announced agreement is on commit or there is none, and
// the hook answers errDeliveryRankCutoverRefused, so the announcer's transaction rolls back with
// the default it set: a database with no row to refuse the value, an empty one, takes no default
// its earlier release's creates would store either. Where the latest announcement names another
// build, the release before's that served after the rollback, the hook applies the widening's own
// text (deliveryRankCutoverMigration), still holding the lock, and goes on. It then reads every
// project, in key order, and takes their owner locks in one events.Broker.LockOwners call, as
// every writer of several owners does before its first append. It reads them after the table lock,
// so they are every project whose row the cutover stores one_board_order in: a read before the
// lock could miss a project whose create was in flight, and a project created after the lock takes
// the default, which no process of the release before ranks by, so it needs no event. It then
// stores one_board_order in every row that holds another value or none, inserts a row holding it
// for each project that has none (a project created before the release that stores the setting in
// a table), and appends one project.updated to every project, whether or not it has a Legion
// setting, as Dispatch's system actor model.DeliveryRankCutoverActor, with the project as
// loadProject reads it, which moves the project's last_seq: the cutover's only write of projects.
// The row writes come before the appends: each changes the project's stored setting, so the
// trigger of 20261212070554 advances the project's rank revision by one, and each event, appended
// after it, carries that revision. A Legion daemon that reads its rank from Dispatch's decision
// stops taking a decision it read before the cutover once it hears its project's event: a daemon
// of this release because the decision holds an earlier rank revision of the project, and a daemon
// of the reader release, which reads no revision, because the decision's read set holds an earlier
// sequence of it. Such a daemon can run for a project with no Legion setting. The hook answers the
// publish of those events, for the announcer to run once the transaction has committed. Before it
// returns, wherever the transaction continues, it sets lock_timeout back to what the transaction
// held before the bound, so the announcer's statements after it wait as they did before it.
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
		// A failed statement leaves the transaction aborted, and the announcer rolls it back.
		if tx.Conn().PgConn().TxStatus() != 'T' {
			return
		}
		if _, restore := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, previous); restore != nil && err == nil {
			committed, err = nil, fmt.Errorf("restore lock_timeout after the delivery rank cutover: %w", restore)
		}
	}()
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
	rows, err := tx.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, fmt.Errorf("read every project under the lock of project_rank_orders: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read every project under the lock of project_rank_orders: %w", err)
	}
	owners := make([]model.Event, len(projects))
	for i, key := range projects {
		owners[i] = projectOwner(key).event("project.updated", model.DeliveryRankCutoverActor, nil)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
		return nil, fmt.Errorf("lock every project: %w", err)
	}
	stored, err := tx.Exec(ctx, `update project_rank_orders set rank_order = 'one_board_order' where rank_order is distinct from 'one_board_order'`)
	if err != nil {
		return nil, fmt.Errorf("store one_board_order in every row of project_rank_orders: %w", err)
	}
	inserted, err := tx.Exec(ctx, `
		insert into project_rank_orders (project_key, rank_order)
		select p.key, 'one_board_order' from projects p
		where not exists (select from project_rank_orders r where r.project_key = p.key)`)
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
	settings, err := tx.Query(ctx, `select project from legion_settings`)
	if err != nil {
		return nil, err
	}
	withSetting, err := pgx.CollectRows(settings, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	twice := map[string]bool{}
	for _, key := range withSetting {
		twice[key] = true
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range owners {
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { appended = append(appended, written) }); err != nil {
				return err
			}
			if twice[projects[i]] {
				if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) { appended = append(appended, written) }); err != nil {
					return err
				}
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

// widenAfterRollback answers errDeliveryRankCutoverRefused while the rollback holds: the fleet's
// latest announced agreement is on commit, this build, or there is none, so no other build has
// served since the rollback script ran. Otherwise it applies the text of the migration that widens
// the check (deliveryRankCutoverMigration), whose version the script left recorded, in tx, which
// holds the lock of project_rank_orders.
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
