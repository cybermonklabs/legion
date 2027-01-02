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

// RankWrite is what a write changes of the delivery orders: Seeds, the issues whose rank, status or
// links it changes, and Enters, those of them that stand in their project's order after it.
type RankWrite struct {
	Seeds  []string
	Enters []string
}

func (w *RankWrite) add(other RankWrite) {
	w.Seeds, w.Enters = append(w.Seeds, other.Seeds...), append(w.Enters, other.Enters...)
}

// RankProjects are the projects of the issues that a write can give another place: All of them, and
// Moved, those whose order the write can move.
type RankProjects struct {
	All   []string
	Moved []string
}

func rankProjectsOf(ctx context.Context, q core.Queryer, write RankWrite) (RankProjects, error) {
	if len(write.Seeds) == 0 {
		return RankProjects{}, nil
	}
	var projects RankProjects
	err := store.AsOwnerIn(ctx, q, store.OwnerFindsMovedRankOrders, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		with recursive reached(key) as (
			select unnest($1::text[])
			union
			select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
		), affected(key) as (
			select key from reached
			union
			select l.issue_key from issue_links l where l.kind = 'blocked_by' and l.target_key = any($1)
		), projects as (
			select i.project_key as key, bool_or(i.key = any($2::text[]) or i.status <> all($3::text[])) as moved
			from affected a cross join lateral (select project_key, key, status from issues where key = a.key offset 0) i group by i.project_key
		)
		select coalesce(array_agg(key order by key), '{}'), coalesce(array_agg(key order by key) filter (where moved), '{}') from projects
	`, write.Seeds, write.Enters, deliveryrank.UnorderedStatuses).Scan(&projects.All, &projects.Moved)
	})
	if err != nil {
		return RankProjects{}, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", write.Seeds, err)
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

// LockRankProjects locks the projects of the issues that the write can give another place, as
// LockRankOrders does. It belongs in an opening (store.BeginInTurn): it gives no lock back before the
// transaction ends, also that of a project that a link took out meanwhile.
func (s *Server) LockRankProjects(ctx context.Context, tx pgx.Tx, write RankWrite) (RankProjects, error) {
	projects, err := rankProjectsOf(ctx, tx, write)
	if err != nil || len(projects.All) == 0 {
		return RankProjects{}, err
	}
	for range ParentLockAttempts {
		owners := make([]store.Owner, len(projects.All))
		for index, project := range projects.All {
			owners[index] = store.ProjectOwner(project)
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return RankProjects{}, err
		}
		held, err := rankProjectsOf(ctx, tx, write)
		if err != nil || slices.Equal(projects.All, held.All) {
			return held, err
		}
		projects = held
	}
	return RankProjects{}, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects.All, "attempts", ParentLockAttempts)
}

// LockRankOrders locks the projects of the issues that the write can give another place: its seeds,
// each issue that blocks one of them through any number of links, and each issue that waits for a
// seed. It returns those of the projects whose order holds such an issue before or after the write.
// The order of another project cannot move, and a new revision of it would tell its readers that an
// issue hidden from them changed. A link that commits while it waits can add a project, so it reads
// the set again under the locks and tries once more.
//
// It reads issues and links that the caller may not see, so each route that reaches it declares
// store.OwnerFindsMovedRankOrders.
func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, write RankWrite, actor model.Actor) ([]string, error) {
	projects, err := rankProjectsOf(ctx, tx, write)
	if err != nil {
		return nil, err
	}
	for range ParentLockAttempts {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if err := s.Deps.Events.LockOwners(ctx, attempt, rankOrderOwners(projects.All, actor)...); err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		held, err := rankProjectsOf(ctx, attempt, write)
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		if slices.Equal(projects.All, held.All) {
			return held.Moved, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
		projects = held
	}
	return nil, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects.All, "attempts", ParentLockAttempts)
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
