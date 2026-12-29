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
	tx, err := s.beginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner(project))
	})
	if err != nil {
		return true, err
	}
	defer tx.Rollback(ctx)
	published, err := s.writePendingRankOrder(ctx, tx, project)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err == nil && published.ID != 0 {
		s.publish(ctx, published)
	}
	return true, err
}

func (s *server) writePendingRankOrder(ctx context.Context, tx pgx.Tx, project string) (model.Event, error) {
	if err := store.ExecLockWait(ctx, tx, `select revision from delivery_rank_project_revisions where project_key = $1 for update`, project); err != nil {
		return model.Event{}, err
	}
	tag, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
	if err != nil || tag.RowsAffected() == 0 {
		return model.Event{}, err
	}
	order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
	if err != nil || order.Unread != nil {
		return model.Event{}, err
	}
	var previous []string
	if err := tx.QueryRow(ctx, `select coalesce((select payload #> '{rank_order,keys}' from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq desc limit 1), '[]'::jsonb)`, project).Scan(&previous); err != nil {
		return model.Event{}, err
	}
	if slices.Equal(previous, order.Keys) {
		return model.Event{}, nil
	}
	event, err := s.rankOrderEvent(ctx, tx, project, model.Actor{Kind: "system", ID: "dispatch"}, order)
	if err != nil {
		return model.Event{}, err
	}
	return s.deps.Events.Append(ctx, tx, event)
}
