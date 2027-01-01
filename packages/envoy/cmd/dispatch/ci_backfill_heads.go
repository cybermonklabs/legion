package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const backfillMergedWithin = 30 * 24 * time.Hour

type backfillHead struct {
	repo, sha string
	open      bool
	issues    []string
}

func (h backfillHead) needed() bool { return h.open || len(h.issues) > 0 }

func (h backfillHead) key() string { return strings.ToLower(h.repo) + "@" + h.sha }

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

func listBackfillHeads(ctx context.Context, pool *store.Pool, statusesOnly bool, now time.Time) (owed, listed []backfillHead, err error) {
	query, args := backfillAllHeads, []any{now.Add(-backfillMergedWithin)}
	if statusesOnly {
		query, args = backfillOpenHeads, nil
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list the heads: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha, &h.open)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the heads: %w", err)
	}
	if !statusesOnly {
		needed, err := headsOpenIssuesNeed(ctx, pool)
		if err != nil {
			return nil, nil, fmt.Errorf("list the merged commits that open issues need: %w", err)
		}
		later := slices.IndexFunc(candidates, func(h backfillHead) bool { return !h.open })
		if later < 0 {
			later = len(candidates)
		}
		candidates = slices.Insert(candidates, later, needed...)
	}
	places := map[string]int{}
	for _, h := range candidates {
		if place, held := places[h.key()]; held {
			listed[place].issues = append(listed[place].issues, h.issues...)
			continue
		}
		places[h.key()] = len(listed)
		listed = append(listed, h)
	}
	for _, h := range listed {
		owes, _, err := backfillOwed(ctx, pool, h, statusesOnly)
		if err != nil {
			return nil, nil, err
		}
		if owes {
			owed = append(owed, h)
		}
	}
	return owed, listed, nil
}

// headsOpenIssuesNeed asks the reader that an issue's results ask, so a pull request that is an issue's
// by a link alone counts here as it does there.
func headsOpenIssuesNeed(ctx context.Context, pool *store.Pool) ([]backfillHead, error) {
	rows, err := pool.Query(ctx, `select key from issues where closed_at is null order by key`)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	type merged struct {
		backfillHead
		at time.Time
	}
	attributor := delivery.NewAttributor()
	var newest []merged
	for _, key := range keys {
		attributed, err := attributor.HeadsAttributedTo(ctx, pool, key, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return nil, err
		}
		slices.SortFunc(attributed, func(a, b delivery.AttributedHead) int { return a.MergeRank - b.MergeRank })
		read := map[string]bool{}
		for _, h := range attributed {
			if repo := strings.ToLower(h.Repo); !h.Open && !read[repo] {
				read[repo] = true
				head := merged{backfillHead: backfillHead{repo: h.Repo, sha: h.HeadSHA, issues: []string{key}}}
				if at := cmp.Or(h.MergedAt, h.EventAt); at != nil {
					head.at = *at
				}
				newest = append(newest, head)
			}
		}
	}
	slices.SortStableFunc(newest, func(a, b merged) int { return b.at.Compare(a.at) })
	heads := make([]backfillHead, len(newest))
	for i, h := range newest {
		heads[i] = h.backfillHead
	}
	return heads, nil
}

func backfillOwed(ctx context.Context, pool *store.Pool, h backfillHead, statusesOnly bool) (owed, known bool, err error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, false, err
	}
	if statusesOnly {
		return head.Known && !head.Whole(), head.Known, nil
	}
	return !head.Known || !head.Whole(), head.Known, nil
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

func judgeBackfilled(ctx context.Context, pool *store.Pool, read backfillRead) (backfillOutcome, string, error) {
	head, err := cievents.Read(ctx, pool, read.head.repo, read.head.sha)
	if err != nil {
		return 0, "", err
	}
	switch {
	case head.Known && head.Whole():
		return backfillWhole, "", nil
	case read.notFound:
		return backfillNotWhole, "GitHub answers not found", nil
	case !head.Known && read.failed:
		return backfillNotWhole, "not read", nil
	case !head.Known && read.answered == 0:
		return backfillNoCI, "", nil
	case !head.Known:
		return backfillNotWhole, "the record holds no answer", nil
	}
	for _, gap := range head.Missing {
		if gap.Reason != cievents.GapSuiteRunning {
			reason := gap.Reason
			if gap.SuiteID > 0 {
				reason += fmt.Sprintf(" at check suite %d", gap.SuiteID)
			}
			return backfillNotWhole, reason, nil
		}
	}
	return backfillRunning, "", nil
}
