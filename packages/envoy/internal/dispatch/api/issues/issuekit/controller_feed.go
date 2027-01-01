package issuekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func issueSubtree(ctx context.Context, q core.Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive subtree(key) as (
		select key from issues where key = $1
		union
		select child.key from subtree parent join issues child on child.parent_key = parent.key
	) select key from subtree order by key`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func issueServes(ctx context.Context, q core.Queryer, keys []string) (map[string]map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with recursive subjects as (select unnest($1::text[]) as key), `+IssueAdvancesTerms+`
		select issue_key, ids || inherited from advances`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	serves := make(map[string]map[string]bool, len(keys))
	for rows.Next() {
		var key string
		var ids []string
		if err := rows.Scan(&key, &ids); err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			set := make(map[string]bool, len(ids))
			for _, id := range ids {
				set[id] = true
			}
			serves[key] = set
		}
	}
	return serves, rows.Err()
}

func controllerFeedIssueProjects(ctx context.Context, q core.Queryer, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select distinct project_key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func addControllerFeedMembershipChanges(ctx context.Context, q core.Queryer, feed *core.ControllerFeed, keys []string, before map[string]map[string]bool) error {
	after, err := issueServes(ctx, q, keys)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `select key, project_key, title from issues where key = any($1) order by key`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, project, title string
		if err := rows.Scan(&key, &project, &title); err != nil {
			return err
		}
		old, newSet := before[key], after[key]
		var changed []string
		for id := range old {
			if !newSet[id] {
				changed = append(changed, id)
			}
		}
		for id := range newSet {
			if !old[id] {
				changed = append(changed, id)
			}
		}
		slices.Sort(changed)
		for _, id := range changed {
			feed.AddMembership(project, key, title, id, newSet[id])
		}
	}
	return rows.Err()
}
