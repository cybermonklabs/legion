package core

import (
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func rankOrderProjects(ctx context.Context, q Queryer, seeds []string) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var projects []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerMaintainsRankOrders, func(q store.Queryer) error {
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
		owners[index] = ProjectOwner(project).Event("", actor, nil)
	}
	return owners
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
	return rankOrders{}, s.writeConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects, "attempts", ParentLockAttempts)
}

func readRankOrders(ctx context.Context, tx pgx.Tx, projects []string) (rankOrders, error) {
	orders := rankOrders{projects: projects, before: make([]deliveryrank.ProjectOrder, len(projects))}
	if len(projects) == 0 {
		return orders, nil
	}
	err := store.AsOwner(ctx, tx, store.OwnerMaintainsRankOrders, func(tx pgx.Tx) error {
		for index, project := range projects {
			order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
			if err != nil {
				return err
			}
			orders.before[index] = order
		}
		return nil
	})
	if err != nil {
		return rankOrders{}, err
	}
	return orders, nil
}

func (s *Server) QueueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		return store.AsOwner(ctx, tx, store.OwnerMaintainsRankOrders, func(tx pgx.Tx) error {
			for index, project := range orders.projects {
				if _, err := tx.Exec(ctx, `insert into delivery_rank_project_revisions (project_key, revision)
					values ($1, 0) on conflict do nothing`, project); err != nil {
					return err
				}
				if err := store.ExecLockWait(ctx, tx, `select revision from delivery_rank_project_revisions where project_key = $1 for update`, project); err != nil {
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
				var revision int64
				if err := tx.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = $1`, project).Scan(&revision); err != nil {
					return fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
				}
				after.Revision = revision
				event, err := s.RankOrderEvent(ctx, tx, project, actor, after)
				if err != nil {
					return err
				}
				var queued error
				store.QueueAsOwner(batch, store.OwnerMaintainsRankOrders, func(batch *store.WriteBatch) {
					queued = s.Deps.Events.QueueAppend(batch, event, func(written model.Event) {
						*appended = append(*appended, &written)
					})
				})
				if queued != nil {
					return queued
				}
			}
			return nil
		})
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
