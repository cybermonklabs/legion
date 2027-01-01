package issuekit

import (
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func rankOrderProjects(ctx context.Context, q core.Queryer, seeds []string) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var projects []string
	if err := q.QueryRow(ctx, `
		select array(select p from delivery_rank_order_projects($1::text[]) p order by p)
	`, seeds).Scan(&projects); err != nil {
		return nil, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", seeds, err)
	}
	return projects, nil
}

func rankOrderOwners(projects []string, actor model.Actor) []model.Event {
	owners := make([]model.Event, len(projects))
	for index, project := range projects {
		owners[index] = ProjectOwner(project).Event(actor)
	}
	return owners
}

// LockRankProjects locks the owner of each project whose delivery-rank order a write of seeds can
// move, and returns those projects. A link that commits before the locks are held can add a project,
// so it reads the projects again under the locks. It belongs in an opening (store.BeginInTurn): it gives
// no lock back before the transaction ends, also that of a project that a link took out meanwhile.
func (s *Server) LockRankProjects(ctx context.Context, tx pgx.Tx, seeds []string) ([]string, error) {
	projects, err := rankOrderProjects(ctx, tx, seeds)
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	for range ParentLockAttempts {
		owners := make([]store.Owner, len(projects))
		for index, project := range projects {
			owners[index] = store.ProjectOwner(project)
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return nil, err
		}
		held, err := rankOrderProjects(ctx, tx, seeds)
		if err != nil || slices.Equal(projects, held) {
			return held, err
		}
		projects = held
	}
	return nil, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects, "attempts", ParentLockAttempts)
}

type rankOrders struct {
	projects []string
	before   []deliveryrank.ProjectOrder
}

// LockRankOrders locks the projects whose delivery order a write of seeds can move, with the projects
// of also in the same sorted call, and reads each order before the write. A link that commits while
// it waits can add a project, so it reads the set again under the locks and tries once more.
func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, seeds []string, actor model.Actor, also ...string) (rankOrders, error) {
	projects, err := rankOrderProjects(ctx, tx, seeds)
	if err != nil {
		return rankOrders{}, err
	}
	for range ParentLockAttempts {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return rankOrders{}, err
		}
		if err := s.Deps.Events.LockOwners(ctx, attempt, rankOrderOwners(slices.Concat(projects, also), actor)...); err != nil {
			_ = attempt.Rollback(ctx)
			return rankOrders{}, err
		}
		held, err := rankOrderProjects(ctx, attempt, seeds)
		if err != nil {
			_ = attempt.Rollback(ctx)
			return rankOrders{}, err
		}
		if slices.Equal(projects, held) {
			if err := attempt.Commit(ctx); err != nil {
				return rankOrders{}, err
			}
			return readRankOrders(ctx, tx, projects)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return rankOrders{}, err
		}
		projects = held
	}
	return rankOrders{}, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects, "attempts", ParentLockAttempts)
}

func readRankOrders(ctx context.Context, tx pgx.Tx, projects []string) (rankOrders, error) {
	orders := rankOrders{projects: projects, before: make([]deliveryrank.ProjectOrder, len(projects))}
	for index, project := range projects {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil {
			return rankOrders{}, err
		}
		orders.before[index] = order
	}
	return orders, nil
}

// lockProjectRows takes the rows of the projects that the events of a write number, in the order of
// their keys, as the trigger events_controller_feed_lock does. A row's lock gives the transaction an
// id, so it stands directly before the write's first write, after the work on its documents.
func lockProjectRows(ctx context.Context, tx pgx.Tx, projects []string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from projects where key = any($1) order by key for no key update`, projects)
}

const RankRevisionQuery = `select revision from delivery_rank_project_revisions where project_key = $1`

func (s *Server) QueueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		for index, project := range orders.projects {
			if _, err := tx.Exec(ctx, `insert into delivery_rank_project_revisions (project_key, revision)
				values ($1, 0) on conflict do nothing`, project); err != nil {
				return err
			}
			if err := store.ExecLockWait(ctx, tx, RankRevisionQuery+` for update`, project); err != nil {
				return err
			}
			after, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
			if err != nil {
				return err
			}
			before := orders.before[index]
			if after.Unread != nil || (before.Unread == nil && slices.Equal(before.Keys, after.Keys)) {
				continue
			}
			if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
				return fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
			}
			if err := tx.QueryRow(ctx, RankRevisionQuery, project).Scan(&after.Revision); err != nil {
				return fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
			}
			event, err := s.RankOrderEvent(ctx, tx, project, actor, after)
			if err != nil {
				return err
			}
			if err := s.Deps.Events.QueueAppend(batch, event, func(written model.Event) {
				*appended = append(*appended, &written)
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Server) RankOrderEvent(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, order deliveryrank.ProjectOrder) (model.Event, error) {
	row, err := s.LoadProject(ctx, tx, project)
	if err != nil {
		return model.Event{}, err
	}
	return model.ProjectUpdated.New(model.Event{ProjectKey: &project}, actor, model.ProjectUpdatedEventPayload{
		Project: row, Changed: []string{model.ProjectRankOrderField},
		RankOrder: &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys},
	}), nil
}
