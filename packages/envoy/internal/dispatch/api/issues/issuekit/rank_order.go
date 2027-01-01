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

// LockRankOrders locks the projects whose delivery order a write of seeds can move, with the projects
// of also in the same sorted call, and returns the first. A link that commits while it waits can add
// a project, so it reads the set again under the locks and tries once more.
func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, seeds []string, actor model.Actor, also ...string) ([]string, error) {
	projects, err := rankOrderProjects(ctx, tx, seeds)
	if err != nil {
		return nil, err
	}
	for range ParentLockAttempts {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if err := s.Deps.Events.LockOwners(ctx, attempt, rankOrderOwners(slices.Concat(projects, also), actor)...); err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		held, err := rankOrderProjects(ctx, attempt, seeds)
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		if slices.Equal(projects, held) {
			return projects, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
		projects = held
	}
	return nil, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects, "attempts", ParentLockAttempts)
}

// QueueRankOrderChanges stages the projects whose delivery order the write can move. The commit
// raises the revision of each, and the publisher reads and publishes the orders after it.
func (s *Server) QueueRankOrderChanges(ledger *docs.Ledger, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	return ledger.Queue(func(batch *store.WriteBatch) error {
		batch.Queue("stage the delivery orders that the write can move", `
			insert into delivery_rank_order_wakes (project_key) select unnest($1::text[])
			on conflict do nothing`, projects)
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
