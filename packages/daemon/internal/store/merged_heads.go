package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
)

const mergedHeadsSQL = `with held as materialized (
		select c.token, c.tree from claims c where c.issue = $2 and c.project = $1)
	select heads.head from issues i
	cross join lateral (
		select i.merge_head
		union all
		select i.next_change_start_head
		union all
		select o.payload->'startAt'->>'mergedHead' from outbox o where o.issue = i.key and o.kind = 'supervise'
		union all
		select d.start_at->>'mergedHead' from held h join pending_task_deliveries d on d.claim_token = h.token
			where h.tree = i.tree
		union all
		select p.head_sha from pull_requests p where p.issue = i.key and p.state = 'merged'
	) heads (head)
	where i.key = $2 and lower(i.project) = $1 and heads.head is not null
	group by heads.head
	order by heads.head collate "C"`

func (s *Store) MergedHeads(ctx context.Context, project, issue string) ([]string, error) {
	what := "read the merged heads of " + issue
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, mergedHeadsSQL, project, issue)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		heads, err := pgx.AppendRows([]string(nil), rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return slices.DeleteFunc(heads, func(head string) bool { return !commitid.Valid(head) }), nil
	})
}
