package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func rankOrderProjects(ctx context.Context, q queryer, seeds []string) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var projects []string
	if err := q.QueryRow(ctx, `
		with recursive reached(key) as (
			select unnest($1::text[])
			union
			select l.target_key from reached r join issue_links l on l.issue_key = r.key and l.kind = 'blocked_by'
		)
		select coalesce(array_agg(distinct i.project_key order by i.project_key), '{}')
		from issues i
		where i.key in (select key from reached)
			or i.key in (select l.issue_key from issue_links l where l.kind = 'blocked_by' and l.target_key = any($1::text[]))
	`, seeds).Scan(&projects); err != nil {
		return nil, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", seeds, err)
	}
	return projects, nil
}

func rankOrderOwners(projects []string, actor model.Actor) []model.Event {
	owners := make([]model.Event, len(projects))
	for index, project := range projects {
		owners[index] = projectOwner(project).event("", actor, nil)
	}
	return owners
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

func (s *server) queueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders) ([]*model.Event, error) {
	var appended []*model.Event
	for index, project := range orders.projects {
		after, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		before := orders.before[index]
		if after.Unread != nil || (before.Unread == nil && slices.Equal(before.Keys, after.Keys)) {
			continue
		}
		if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
			return nil, fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
		}
		var revision int64
		if err := tx.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = $1`, project).Scan(&revision); err != nil {
			return nil, fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
		}
		row, err := s.loadProject(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		event, err := s.queueEvent(ledger, projectOwner(project).event("project.updated", actor, model.ProjectRankOrderEventPayload{
			Project: row, Changed: []string{model.ProjectRankOrderField},
			RankOrder: model.ProjectRankOrder{Revision: revision, Keys: after.Keys},
		}))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
