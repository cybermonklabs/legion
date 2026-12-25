package api

import (
	"context"
	"errors"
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

func publishedRankOrder(ctx context.Context, q queryer, project string) ([]string, bool, error) {
	var keys []string
	err := q.QueryRow(ctx, `
		select array(select jsonb_array_elements_text(e.payload->'rank_order'->'keys'))
		from events e
		where e.project_key = $1 and e.type = 'project.updated' and jsonb_typeof(e.payload->'rank_order') = 'object'
		order by e.seq desc
		limit 1
	`, project).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the delivery-rank order %s last published: %w", project, err)
	}
	return keys, true, nil
}

func (s *server) queueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, projects []string) ([]*model.Event, error) {
	var appended []*model.Event
	for _, project := range projects {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		if order.Unread != nil {
			continue
		}
		published, found, err := publishedRankOrder(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		if slices.Equal(order.Keys, published) && (found || len(order.Keys) == 0) {
			continue
		}
		var revision int64
		if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
			return nil, fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
		}
		if err := tx.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = $1`, project).Scan(&revision); err != nil {
			return nil, fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
		}
		row, err := s.loadProject(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		event, err := s.queueEvent(ledger, projectOwner(project).event("project.updated", actor, model.ProjectRankOrderEventPayload{
			Project: row, Changed: []string{model.ProjectRankOrderField},
			RankOrder: model.ProjectRankOrder{Revision: revision, Keys: order.Keys},
		}))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
