package core

import (
	"context"
	"errors"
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
			with linked as (
				select p from delivery_rank_linked_projects($2::text[] || $3::text[]) p
			), counting as (
				select p from delivery_rank_order_projects($2::text[] || array(
					select links.blocker from unnest($3::text[], $4::text[]) as links(blocker, project)
					where not exists (select from projects where key = links.project and visibility = 'private'))) p
				union select unnest($1::text[])
			)
			select array(select p from linked order by p), array(select p from linked join counting using (p) order by p)
		`, inputs.projects, inputs.issues, inputs.blockers, inputs.blockedProjects).Scan(&linked, &counting)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the projects whose delivery-rank order %v and %v can move: %w", inputs.issues, inputs.blockers, err)
	}
	return linked, counting, nil
}

type rankOrders struct {
	inputs   rankOrderInputs
	projects []string
	before   map[string]deliveryrank.ProjectOrder
}

// LockRankOrders locks the owner of each project that links reach from the write's issues, with others, and reads the
// orders that count those issues.
func LockRankOrders(ctx context.Context, tx pgx.Tx, inputs rankOrderInputs, others ...store.Owner) (rankOrders, error) {
	orders := rankOrders{inputs: inputs}
	if len(inputs.issues)+len(inputs.blockers) == 0 {
		return orders, nil
	}
	var counting []string
	var err error
	if orders.projects, counting, err = inputs.lock(ctx, tx, others); err != nil {
		return rankOrders{}, err
	}
	orders.before, err = readRankOrders(ctx, tx, counting)
	return orders, err
}

var errRankOrdersReachFurther = errors.New("a link that committed while the project owners were awaited leads to another project")

// lock takes its set in a savepoint and finds it again, because a link can commit during the wait and lead further. An
// attempt whose set grew gives back every lock before the next one takes the larger set, so all of them are taken in one
// order. A set that did not grow is final: a write of a link first locks the owners of the projects at both its ends.
func (inputs rankOrderInputs) lock(ctx context.Context, tx pgx.Tx, others []store.Owner) (projects, counting []string, err error) {
	if projects, counting, err = inputs.reach(ctx, tx); err != nil {
		return nil, nil, err
	}
	owners := slices.Clone(others)
	unlocked := func(project string) bool { return !slices.Contains(owners, store.ProjectOwner(project)) }
	for {
		for _, project := range projects {
			if unlocked(project) {
				owners = append(owners, store.ProjectOwner(project))
			}
		}
		err = pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) (err error) {
			if err := store.LockOwners(ctx, tx, owners...); err != nil {
				return err
			}
			projects, counting, err = inputs.reach(ctx, tx)
			if err == nil && slices.ContainsFunc(projects, unlocked) {
				return errRankOrdersReachFurther
			}
			return err
		})
		if !errors.Is(err, errRankOrdersReachFurther) {
			return projects, counting, err
		}
	}
}

func readRankOrders(ctx context.Context, tx pgx.Tx, projects []string) (map[string]deliveryrank.ProjectOrder, error) {
	orders := make(map[string]deliveryrank.ProjectOrder, len(projects))
	return orders, store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) error {
		for _, project := range projects {
			order, err := deliveryrank.ReadProjectOrder(ctx, q, project)
			if err != nil {
				return err
			}
			orders[project] = order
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
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsProjectOrder, func(tx pgx.Tx) error {
		return store.ExecLockWait(ctx, tx, `select delivery_rank_lock_revisions($1::text[])`, orders.projects)
	}); err != nil {
		return err
	}
	_, counting, err := orders.inputs.reach(ctx, tx)
	if err != nil {
		return err
	}
	counting = slices.DeleteFunc(counting, func(project string) bool { return !slices.Contains(orders.projects, project) })
	written, err := readRankOrders(ctx, tx, counting)
	if err != nil {
		return err
	}
	for _, project := range counting {
		before, after := orders.before[project], written[project]
		if after.Unread != nil ||
			before.Unread == nil && before.Revision == after.Revision && slices.Equal(before.Keys, after.Keys) {
			continue
		}
		if err := store.AsOwner(ctx, tx, store.OwnerRecordsProjectOrder, func(tx pgx.Tx) (err error) {
			after.Revision, err = advanceRankRevision(ctx, tx, project)
			return err
		}); err != nil {
			return err
		}
		var event model.Event
		if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsProjectOrderInputs, func(q store.Queryer) (err error) {
			event, err = s.RankOrderEvent(ctx, q, project, actor, after)
			return err
		}); err != nil {
			return err
		}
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
	return ProjectOwner(project).Event(model.ProjectUpdatedEventType, actor, payload), nil
}
