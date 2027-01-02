package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const backfillMergedWithin = 30 * 24 * time.Hour

type backfillHead struct {
	repo, sha string
	open      bool
}

func (h backfillHead) owner() string {
	owner, _, _ := strings.Cut(h.repo, "/")
	return strings.ToLower(owner)
}

const backfillAllHeads = `select repo, head_sha, turn = 1 from (
		select repo, head_sha, 1 as turn, event_at as at from pull_request_heads where state = 'open'
		union all
		select h.repo, h.head_sha, case when i.key is not null and i.closed_at is null then 2 else 3 end, coalesce(h.merged_at, h.event_at)
			from pull_request_heads h left join issues i on i.key = h.issue_key
			where h.state = 'merged' and coalesce(h.merged_at, h.event_at) >= $1
		union all
		select f.repo, f.head_sha, 4, f.event_at from pull_request_former_heads f
			join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
	) heads order by turn, at desc nulls last, repo, head_sha`

const backfillOpenHeads = `select repo, head_sha, true from pull_request_heads where state = 'open' order by 1, 2`

func listBackfillHeads(ctx context.Context, pool *store.Pool, statusesOnly bool, now time.Time) ([]backfillHead, int, error) {
	query, args := backfillAllHeads, []any{now.Add(-backfillMergedWithin)}
	if statusesOnly {
		query, args = backfillOpenHeads, nil
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list the heads: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha, &h.open)
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list the heads: %w", err)
	}
	seen := map[string]bool{}
	var heads []backfillHead
	for _, h := range candidates {
		key := strings.ToLower(h.repo) + "@" + h.sha
		if seen[key] {
			continue
		}
		seen[key] = true
		owed, err := backfillOwed(ctx, pool, h, statusesOnly)
		if err != nil {
			return nil, 0, err
		}
		if owed {
			heads = append(heads, h)
		}
	}
	return heads, len(seen), nil
}

func backfillOwed(ctx context.Context, pool *store.Pool, h backfillHead, statusesOnly bool) (bool, error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, err
	}
	if statusesOnly {
		return head.Known && !head.Whole(), nil
	}
	return !head.Known || !head.Whole(), nil
}

func heldBehindAnyReceipt(gap cievents.Gap) bool {
	return gap.Reason == cievents.GapCICopyNotApplied
}

func heldContexts(ctx context.Context, pool *store.Pool, h backfillHead) (map[string]bool, error) {
	want, err := cievents.ReadStatusBackfillContexts(ctx, pool, h.repo, h.sha)
	if err != nil {
		return nil, fmt.Errorf("read the contexts held at %s@%s: %w", h.repo, h.sha, err)
	}
	return want, nil
}

type backfillOutcome int

const (
	backfillWhole backfillOutcome = iota
	backfillRunning
	backfillNoCI
	backfillNotWhole
)

func judgeBackfilled(ctx context.Context, pool *store.Pool, h backfillHead, answered int, failed bool) (backfillOutcome, error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return 0, err
	}
	switch {
	case !head.Known && answered == 0 && !failed && !slices.ContainsFunc(head.Missing, heldBehindAnyReceipt):
		return backfillNoCI, nil
	case !head.Known:
		return backfillNotWhole, nil
	case head.Whole():
		return backfillWhole, nil
	}
	for _, gap := range head.Missing {
		if gap.Reason != cievents.GapSuiteRunning {
			return backfillNotWhole, nil
		}
	}
	return backfillRunning, nil
}
