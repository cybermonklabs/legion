package issuekit

import (
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func rankOrderProjects(ctx context.Context, q core.Queryer, seeds []string) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var projects []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerPublishesRankOrders, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select array(select p from delivery_rank_order_projects($1::text[]) p order by p)
		`, seeds).Scan(&projects)
	}); err != nil {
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

// LockRankOrders locks the projects whose delivery order a write of seeds can move, and
// reads each order before the write. A link that commits while it waits can add a project, so it reads
// the set again under the locks and tries once more.
func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, seeds []string, actor model.Actor) (rankOrders, error) {
	projects, err := rankOrderProjects(ctx, tx, seeds)
	if err != nil {
		return rankOrders{}, err
	}
	for range ParentLockAttempts {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return rankOrders{}, err
		}
		if err := s.Deps.Events.LockOwners(ctx, attempt, rankOrderOwners(projects, actor)...); err != nil {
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
	if err := store.AsOwner(ctx, tx, store.OwnerPublishesRankOrders, func(tx pgx.Tx) (err error) {
		for index, project := range projects {
			if orders.before[index], err = deliveryrank.ReadProjectOrder(ctx, tx, project); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return rankOrders{}, err
	}
	return orders, nil
}

func (orders rankOrders) feedBeside(project string) core.ControllerFeed {
	if !slices.ContainsFunc(orders.projects, func(moved string) bool { return moved != project }) {
		return core.ControllerFeed{}
	}
	return core.ControllerFeed{Projects: append(slices.Clone(orders.projects), project)}
}

const RankRevisionQuery = `select revision from delivery_rank_project_revisions where project_key = $1`

func (s *Server) QueueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		var moved []model.Event
		if err := store.AsOwner(ctx, tx, store.OwnerPublishesRankOrders, func(tx pgx.Tx) error {
			for index, project := range orders.projects {
				event, err := s.movedRankOrder(ctx, tx, project, actor, orders.before[index])
				if err != nil {
					return err
				}
				if event != nil {
					moved = append(moved, *event)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		var err error
		store.QueueAsOwner(batch, store.OwnerPublishesRankOrders, func(batch *store.WriteBatch) {
			for _, event := range moved {
				if err = s.Deps.Events.QueueAppend(batch, event, func(written model.Event) {
					*appended = append(*appended, &written)
				}); err != nil {
					return
				}
			}
		})
		return err
	})
}

func (s *Server) movedRankOrder(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, before deliveryrank.ProjectOrder) (*model.Event, error) {
	if _, err := tx.Exec(ctx, `insert into delivery_rank_project_revisions (project_key, revision)
		values ($1, 0) on conflict do nothing`, project); err != nil {
		return nil, err
	}
	if err := store.ExecLockWait(ctx, tx, RankRevisionQuery+` for update`, project); err != nil {
		return nil, err
	}
	after, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	if after.Unread != nil || (before.Unread == nil && slices.Equal(before.Keys, after.Keys)) {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
		return nil, fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
	}
	if err := tx.QueryRow(ctx, RankRevisionQuery, project).Scan(&after.Revision); err != nil {
		return nil, fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
	}
	event, err := s.RankOrderEvent(ctx, tx, project, actor, &model.ProjectRankOrder{Revision: after.Revision, Keys: after.Keys})
	if err != nil {
		return nil, err
	}
	return &event, nil
}

// RankOrderEvent is the project.updated that tells the project's order. With no order, it asks the project's daemon to read
// its issues and its order again.
func (s *Server) RankOrderEvent(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, order *model.ProjectRankOrder) (model.Event, error) {
	row, err := s.LoadProject(ctx, tx, project)
	if err != nil {
		return model.Event{}, err
	}
	return model.ProjectUpdated.New(model.Event{ProjectKey: &project}, actor, model.ProjectUpdatedEventPayload{
		Project: row, Changed: []string{model.ProjectRankOrderField}, RankOrder: order,
	}), nil
}
