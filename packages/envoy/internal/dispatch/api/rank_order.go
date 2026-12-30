package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func rankOrderProjects(ctx context.Context, q queryer, seeds []string) ([]string, error) {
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

func lockBoardOrderDependencies(ctx context.Context, tx pgx.Tx, issue string, rewritten []string) ([]string, error) {
	var blockers []string
	if err := tx.QueryRow(ctx, `select array(select target_key from issue_links
		where issue_key = $1 and kind = 'blocked_by')`, issue).Scan(&blockers); err != nil {
		return nil, err
	}
	projects, err := rankOrderProjects(ctx, tx, slices.Concat([]string{issue}, blockers, rewritten))
	if err != nil {
		return nil, err
	}
	ordered, err := docs.ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return nil, err
	}
	for _, project := range ordered {
		if err := lockProjectIssueDependencies(ctx, tx, project); err != nil {
			return nil, err
		}
	}
	return projects, nil
}

func projectOwnersOf(projects []string, extra string) []store.Owner {
	owners := make([]store.Owner, 0, len(projects)+1)
	for _, project := range projects {
		owners = append(owners, store.ProjectOwner(project))
	}
	if extra != "" && !slices.Contains(projects, extra) {
		owners = append(owners, store.ProjectOwner(extra))
	}
	return owners
}

func holdsRankOrderProjects(owners []store.Owner, projects []string) bool {
	held := make(map[string]bool, len(owners))
	for _, owner := range owners {
		held[owner.Key] = true
	}
	return !slices.ContainsFunc(projects, func(project string) bool { return !held[project] })
}

type issueWriteProjectContended struct {
	owner store.Owner
}

func (e *issueWriteProjectContended) Error() string {
	return fmt.Sprintf("project %s's owner lock is held", e.owner.Key)
}

func tryIssueWriteProjects(ctx context.Context, tx pgx.Tx, owners []store.Owner) error {
	if len(owners) > 1 {
		keys := make([]string, len(owners))
		byKey := make(map[string]store.Owner, len(owners))
		for i, owner := range owners {
			keys[i] = owner.LockKey()
			byKey[keys[i]] = owner
		}
		ordered, err := docs.ProjectsInLockOrder(ctx, tx, keys)
		if err != nil {
			return err
		}
		owners = make([]store.Owner, len(ordered))
		for i, key := range ordered {
			owners[i] = byKey[key]
		}
	}
	held, err := store.TryLockOwners(ctx, tx, owners...)
	if err != nil || len(held) == len(owners) {
		return err
	}
	for _, owner := range owners {
		if !slices.Contains(held, owner) {
			return &issueWriteProjectContended{owner: owner}
		}
	}
	return nil
}

type rankOrders struct {
	projects []string
	before   []deliveryrank.ProjectOrder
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

func (s *server) queueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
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
			event, err := s.rankOrderEvent(ctx, tx, project, actor, after)
			if err != nil {
				return err
			}
			if err := s.deps.Events.QueueAppend(batch, event, func(written model.Event) {
				*appended = append(*appended, &written)
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *server) rankOrderEvent(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, order deliveryrank.ProjectOrder) (model.Event, error) {
	row, err := s.loadProject(ctx, tx, project)
	if err != nil {
		return model.Event{}, err
	}
	return projectOwner(project).event("project.updated", actor, model.ProjectRankOrderEventPayload{
		Project: row, Changed: []string{model.ProjectRankOrderField},
		RankOrder: model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys},
	}), nil
}

func (s *server) runRankOrders(ctx context.Context, wake <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		for ctx.Err() == nil {
			more, err := s.publishPendingRankOrder(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "dispatch: publish committed project order", "error", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
				continue
			}
			if !more {
				break
			}
		}
	}
}

func (s *server) publishPendingRankOrder(ctx context.Context) (bool, error) {
	var project string
	if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from delivery_rank_order_wakes
		where advanced order by writer, project_key limit 1`).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	var published model.Event
	err := pgx.BeginFunc(ctx, s.deps.Store.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		if err := store.ExecLockWait(ctx, tx, `select revision from delivery_rank_project_revisions where project_key = $1 for update`, project); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil || order.Unread != nil {
			return err
		}
		var previous []string
		if err := tx.QueryRow(ctx, `select coalesce((select payload #> '{rank_order,keys}' from events
			where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
			order by seq desc limit 1), '[]'::jsonb)`, project).Scan(&previous); err != nil {
			return err
		}
		if slices.Equal(previous, order.Keys) {
			return nil
		}
		event, err := s.rankOrderEvent(ctx, tx, project, model.Actor{Kind: "system", ID: "dispatch"}, order)
		if err != nil {
			return err
		}
		published, err = s.deps.Events.Append(ctx, tx, event)
		return err
	})
	if err == nil && published.ID != 0 {
		s.publish(ctx, published)
	}
	return true, err
}
