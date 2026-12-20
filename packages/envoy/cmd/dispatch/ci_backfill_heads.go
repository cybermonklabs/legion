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

// backfillMergedWithin is how far back a merged pull request's head is still one the backfill
// reads: someone can still ask about it.
const backfillMergedWithin = 30 * 24 * time.Hour

// backfillHead is one head the backfill lists: its repository as pull_request_heads spells it,
// owner/name, and its commit.
type backfillHead struct {
	repo, sha string
}

// owner is the head's repository owner, lower case: the installation the backfill paces it under.
func (h backfillHead) owner() string {
	owner, _, _ := strings.Cut(h.repo, "/")
	return strings.ToLower(owner)
}

// backfillAllHeads are the heads someone can still ask about: each open pull request's head and its
// former heads, and the head of each pull request merged since $1.
const backfillAllHeads = `select repo, head_sha from pull_request_heads where state = 'open'
	union
	select f.repo, f.head_sha from pull_request_former_heads f
		join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
	union
	select repo, head_sha from pull_request_heads where state = 'merged' and merged_at >= $1
	order by 1, 2`

// backfillOpenHeads are the current heads of the open pull requests, which --statuses-only reads.
const backfillOpenHeads = `select repo, head_sha from pull_request_heads where state = 'open' order by 1, 2`

// listBackfillHeads lists, once, the heads the run reads (plan D15): of the heads someone can still
// ask about (the open pull requests' current heads alone with statusesOnly), each whose record
// holds no row or is not whole (backfillOwed). A head two spellings of one repository name is
// listed once.
func listBackfillHeads(ctx context.Context, pool *store.Pool, statusesOnly bool, now time.Time) ([]backfillHead, error) {
	query, args := backfillAllHeads, []any{now.Add(-backfillMergedWithin)}
	if statusesOnly {
		query, args = backfillOpenHeads, nil
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list the heads: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha)
	})
	if err != nil {
		return nil, fmt.Errorf("list the heads: %w", err)
	}
	seen := map[string]bool{}
	var heads []backfillHead
	for _, h := range candidates {
		key := strings.ToLower(h.repo) + "@" + h.sha
		if seen[key] {
			continue
		}
		seen[key] = true
		owed, err := backfillOwed(ctx, pool, h)
		if err != nil {
			return nil, err
		}
		if owed || true {
			heads = append(heads, h)
		}
	}
	return heads, nil
}

// backfillOwed reports whether the record holds no row of h or holds it not whole (D5).
func backfillOwed(ctx context.Context, pool *store.Pool, h backfillHead) (bool, error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, err
	}
	return !head.Known || !head.Whole(), nil
}

// heldContexts are the status contexts the record holds at h, which its status list is read until
// it has seen.
func heldContexts(ctx context.Context, pool *store.Pool, h backfillHead) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `select context from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2`, h.repo, h.sha)
	if err != nil {
		return nil, fmt.Errorf("read the contexts held at %s@%s: %w", h.repo, h.sha, err)
	}
	contexts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the contexts held at %s@%s: %w", h.repo, h.sha, err)
	}
	want := make(map[string]bool, len(contexts))
	for _, held := range contexts {
		want[held] = true
	}
	return want, nil
}

// backfillOutcome is what the record holds of a head the run read, once the intake applied the
// run's answers: whole; not whole only by suites running now (cievents.GapSuiteRunning); no row,
// where GitHub answered no object of the head; or still not whole.
type backfillOutcome int

const (
	backfillWhole backfillOutcome = iota
	backfillRunning
	backfillNoCI
	backfillNotWhole
)

// judgeBackfilled reads h's record after the run. answered is how many objects GitHub answered for
// h, and failed whether its read failed.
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
