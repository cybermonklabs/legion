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

type rankOrderInputs struct {
	projects, issues          []string
	blockers, blockedProjects []string
}

func (inputs *rankOrderInputs) add(project string, issues, blockers []string) {
	inputs.projects = append(inputs.projects, project)
	inputs.issues = append(inputs.issues, issues...)
	inputs.blockers = append(inputs.blockers, blockers...)
	inputs.blockedProjects = append(inputs.blockedProjects, slices.Repeat([]string{project}, len(blockers))...)
}

func (inputs rankOrderInputs) reach(ctx context.Context, tx pgx.Tx) (linked, counting []string, err error) {
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select array(select p from delivery_rank_linked_projects($2::text[] || $3::text[]) p order by p),
			       array(select p from delivery_rank_order_projects($2::text[] || array(
			                 select links.blocker from unnest($3::text[], $4::text[]) as links(blocker, project)
			                 where not exists (select from projects where key = links.project and visibility = 'private'))) p
			             union select unnest($1::text[]))
		`, inputs.projects, inputs.issues, inputs.blockers, inputs.blockedProjects).Scan(&linked, &counting)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the projects whose delivery-rank order %v and %v can move: %w", inputs.issues, inputs.blockers, err)
	}
	return linked, counting, nil
}

func rankOrderOwners(projects []string, actor model.Actor) []model.Event {
	owners := make([]model.Event, len(projects))
	for index, project := range projects {
		owners[index] = ProjectOwner(project).Event("", actor, nil)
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

func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, inputs rankOrderInputs, actor model.Actor) (rankOrders, error) {
	orders, err := selectRankOrders(ctx, tx, inputs)
	if err != nil {
		return rankOrders{}, err
	}
	if err := s.Deps.Events.LockOwners(ctx, tx, rankOrderOwners(orders.projects, actor)...); err != nil {
		return rankOrders{}, err
	}
	return orders, orders.readBefore(ctx, tx)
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

func (s *Server) QueueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		return s.queueMovedRankOrders(ctx, tx, batch, actor, orders, func(written model.Event) {
			*appended = append(*appended, &written)
		})
	})
}

func (s *Server) queueMovedRankOrders(ctx context.Context, tx pgx.Tx, batch *store.WriteBatch, actor model.Actor, orders rankOrders, appended func(model.Event)) error {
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
			event, err = s.RankOrderEvent(ctx, q, project, actor, after)
			return err
		}); err != nil {
			return err
		}
		var err error
		store.QueueAsOwner(batch, store.OwnerRecordsProjectOrder, func(batch *store.WriteBatch) {
			err = s.Deps.Events.QueueAppend(batch, event, appended)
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

func (s *Server) RankOrderEvent(ctx context.Context, q store.Queryer, project string, actor model.Actor, order deliveryrank.ProjectOrder) (model.Event, error) {
	row, err := s.LoadProject(ctx, q, project)
	if err != nil {
		return model.Event{}, err
	}
	payload := model.ProjectRankOrderEventPayload{Project: row, Changed: []string{model.ProjectRankOrderField}}
	if order.Unread == nil {
		payload.RankOrder = &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys}
	}
	return ProjectOwner(project).Event(ProjectUpdatedEventType, actor, payload), nil
}
