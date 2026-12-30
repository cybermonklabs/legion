package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const backfillMergedWithin = 30 * 24 * time.Hour

type backfillHead struct {
	repo, sha string
}

func (h backfillHead) owner() string {
	owner, _, _ := strings.Cut(h.repo, "/")
	return strings.ToLower(owner)
}

const backfillAllHeads = `select repo, head_sha from pull_request_heads where state = 'open'
	union
	select f.repo, f.head_sha from pull_request_former_heads f
		join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
	union
	select repo, head_sha from pull_request_heads where state = 'merged' and coalesce(merged_at, event_at) >= $1
	order by 1, 2`

const backfillOpenHeads = `select repo, head_sha from pull_request_heads where state = 'open' order by 1, 2`

type backfillSelection struct {
	owed     []backfillHead
	listed   int
	verified map[string]bool
}

func listBackfillHeads(ctx context.Context, pool *store.Pool, statusesOnly bool, now time.Time) (backfillSelection, error) {
	query, args := backfillAllHeads, []any{now.Add(-backfillMergedWithin)}
	if statusesOnly {
		query, args = backfillOpenHeads, nil
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return backfillSelection{}, fmt.Errorf("list the heads: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha)
	})
	if err != nil {
		return backfillSelection{}, fmt.Errorf("list the heads: %w", err)
	}
	seen := map[string]bool{}
	selection := backfillSelection{verified: map[string]bool{}}
	for _, h := range candidates {
		repo := strings.ToLower(h.repo)
		key := repo + "@" + h.sha
		if seen[key] {
			continue
		}
		seen[key] = true
		owed, whole, err := backfillOwed(ctx, pool, h, statusesOnly)
		if err != nil {
			return backfillSelection{}, err
		}
		switch {
		case owed:
			selection.owed = append(selection.owed, h)
		case whole:
			selection.verified[repo] = true
		}
	}
	selection.listed = len(seen)
	return selection, nil
}

func backfillOwed(ctx context.Context, pool *store.Pool, h backfillHead, statusesOnly bool) (owed, whole bool, err error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, false, err
	}
	whole = head.Known && head.Whole()
	return !whole && (head.Known || !statusesOnly), whole, nil
}

func heldContexts(ctx context.Context, pool *store.Pool, h backfillHead) (map[string]bool, error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return nil, fmt.Errorf("read the contexts held at %s@%s: %w", h.repo, h.sha, err)
	}
	want := make(map[string]bool, len(head.Statuses))
	for _, held := range head.Statuses {
		want[held.Context] = true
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
	case !head.Known && answered == 0 && !failed:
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
