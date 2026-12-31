package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

const mergedHeadsSQL = `select heads.head from issues i
	cross join lateral (
		select i.merge_head where i.merge_head_confirmed
			and lower(i.merge_repo) = lower(coalesce(nullif(i.github_repo, ''), i.repo))
		union all
		select p.head_sha from pull_requests p
			where p.issue = i.key and p.state = 'merged' and p.head_confirmed
			and lower(p.repo) = lower(coalesce(nullif(i.github_repo, ''), i.repo))
	) heads (head)
	where i.key = $2 and lower(i.project) = $1
		and coalesce(nullif(i.github_repo, ''), i.repo, '') <> '' and heads.head is not null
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
		valid := heads[:0]
		for _, head := range heads {
			if commitid.Valid(head) && !commitid.Zero(head) {
				valid = append(valid, head)
			}
		}
		if len(valid) == 0 {
			return nil, nil
		}
		return valid, nil
	})
}
