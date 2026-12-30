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

type rankOrderInputs struct {
	project          string
	issues, blockers []string
}

func (inputs rankOrderInputs) reach(ctx context.Context, tx pgx.Tx) (linked, counting []string, err error) {
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select array(select p from delivery_rank_linked_projects($2::text[] || $3::text[]) p order by p),
			       array(select p from delivery_rank_order_projects($2::text[] || case
			                 when exists (select from projects where key = $1::text and visibility = 'private') then '{}'::text[]
			                 else $3::text[] end) p
			             union select $1::text)
		`, inputs.project, inputs.issues, inputs.blockers).Scan(&linked, &counting)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the projects whose delivery-rank order %v and %v can move: %w", inputs.issues, inputs.blockers, err)
	}
	return linked, counting, nil
}

func rankOrderOwners(projects []string, actor model.Actor) []model.Event {
	owners := make([]model.Event, len(projects))
	for index, project := range projects {
		owners[index] = projectOwner(project).event("", actor, nil)
	}
	return owners
}

type rankOrders struct {
	inputs             rankOrderInputs
	projects, counting []string
	before             map[string]deliveryrank.ProjectOrder
}

func selectRankOrders(ctx context.Context, tx pgx.Tx, inputs rankOrderInputs) (rankOrders, error) {
	orders := rankOrders{inputs: inputs}
	if len(inputs.issues)+len(inputs.blockers) == 0 {
		return orders, nil
	}
	var err error
	orders.projects, orders.counting, err = inputs.reach(ctx, tx)
	return orders, err
}

func (orders *rankOrders) readBefore(ctx context.Context, tx pgx.Tx) error {
	if len(orders.projects) == 0 {
		return nil
	}
	orders.before = make(map[string]deliveryrank.ProjectOrder, len(orders.projects))
	return store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
		for _, project := range orders.projects {
			if !slices.Contains(orders.counting, project) {
				continue
			}
			order, err := deliveryrank.ReadProjectOrder(ctx, q, project)
			if err != nil {
				return err
			}
			orders.before[project] = order
		}
		return nil
	})
}

func (s *server) queueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		return s.queueMovedRankOrders(ctx, tx, batch, actor, orders, func(written model.Event) {
			*appended = append(*appended, &written)
		})
	})
}

func (s *server) queueMovedRankOrders(ctx context.Context, tx pgx.Tx, batch *store.WriteBatch, actor model.Actor, orders rankOrders, appended func(model.Event)) error {
	if len(orders.projects) == 0 {
		return nil
	}
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsProjectOrder, func(tx pgx.Tx) error {
		return store.ExecLockWait(ctx, tx, `select delivery_rank_lock_revisions($1::text[])`, orders.projects)
	}); err != nil {
		return err
	}
	counting := orders.counting
	if len(orders.before) < len(orders.projects) {
		var err error
		if _, counting, err = orders.inputs.reach(ctx, tx); err != nil {
			return err
		}
	}
	for _, project := range orders.projects {
		before, counted := orders.before[project]
		if !counted && !slices.Contains(counting, project) {
			continue
		}
		var after deliveryrank.ProjectOrder
		if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
			var err error
			after, err = deliveryrank.ReadProjectOrder(ctx, q, project)
			return err
		}); err != nil {
			return err
		}
		if after.Unread != nil || (before.Unread == nil && slices.Equal(before.Keys, after.Keys)) {
			continue
		}
		if err := store.AsOwner(ctx, tx, store.OwnerRecordsProjectOrder, func(tx pgx.Tx) error {
			var err error
			after.Revision, err = advanceRankRevision(ctx, tx, project)
			return err
		}); err != nil {
			return err
		}
		var event model.Event
		if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
			var err error
			event, err = s.rankOrderEvent(ctx, q, project, actor, after)
			return err
		}); err != nil {
			return err
		}
		var err error
		store.QueueAsOwner(batch, store.OwnerRecordsProjectOrder, func(batch *store.WriteBatch) {
			err = s.deps.Events.QueueAppend(batch, event, appended)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func advanceRankRevision(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
		return 0, fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
	}
	var revision int64
	if err := tx.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = $1`, project).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
	}
	return revision, nil
}

func (s *server) rankOrderEvent(ctx context.Context, q store.Queryer, project string, actor model.Actor, order deliveryrank.ProjectOrder) (model.Event, error) {
	row, err := s.loadProject(ctx, q, project)
	if err != nil {
		return model.Event{}, err
	}
	payload := model.ProjectRankOrderEventPayload{Project: row, Changed: []string{model.ProjectRankOrderField}}
	if order.Unread == nil {
		payload.RankOrder = &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys}
	}
	return projectOwner(project).event(projectUpdatedEventType, actor, payload), nil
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
		if err != nil {
			return err
		}
		if order.Unread != nil {
			var private bool
			if err := tx.QueryRow(ctx, `select exists (select from projects where visibility = $1)`, model.ProjectPrivate).Scan(&private); err != nil || !private {
				return err
			}
		}
		var previous int64
		if err := tx.QueryRow(ctx, `select coalesce((select (payload #>> '{rank_order,revision}')::bigint from events
			where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
			order by seq desc limit 1), 0)`, project).Scan(&previous); err != nil {
			return err
		}
		if previous >= order.Revision {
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
