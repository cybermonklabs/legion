package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
)

const backfillMergedWithin = 30 * 24 * time.Hour

type backfillScope int

const (
	backfillEveryHead backfillScope = iota
	backfillStatuses
	backfillNeededByOpen
	backfillNeededByAll
)

// newestMerge says that the commit is the newest one that an issue merged in its repository.
type backfillHead struct {
	repo, sha         string
	open, newestMerge bool
	issues            []string
	mergedAt          *time.Time
}

func (h backfillHead) needed() bool { return h.open || h.newestMerge }

func (h backfillHead) neededBy() string {
	if len(h.issues) == 0 {
		return ""
	}
	return " (needed by " + strings.Join(h.issues, ", ") + ")"
}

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

const backfillOpenIssues = `select key from issues where closed_at is null order by key`

// document_blocks does not store which checks CI proves, so only the document's text tells.
var backfillClosedIssues = `select i.key from issues i join artifacts a on a.issue_key = i.key and ` + inboxsql.AliasedVerificationRole + `
	where i.closed_at is not null and (select ` + dispatchversions.TextOf("v") + ` from artifact_versions v
		where v.artifact_id = a.id order by v.number desc limit 1) like '%ci_check=%' order by i.key`

func listBackfillHeads(ctx context.Context, pool *store.Pool, scope backfillScope, now time.Time) (owed, listed []backfillHead, err error) {
	var candidates []backfillHead
	switch scope {
	case backfillEveryHead:
		candidates, err = storedHeads(ctx, pool, backfillAllHeads, now.Add(-backfillMergedWithin))
	case backfillStatuses:
		candidates, err = storedHeads(ctx, pool, backfillOpenHeads)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list the heads: %w", err)
	}
	needed, openHeads, err := headsIssuesNeed(ctx, pool, backfillOpenIssues)
	if err != nil {
		return nil, nil, fmt.Errorf("list the commits that open issues need: %w", err)
	}
	if scope != backfillStatuses {
		later := slices.IndexFunc(candidates, func(h backfillHead) bool { return !h.open })
		if later < 0 {
			later = len(candidates)
		}
		candidates = slices.Insert(candidates, later, needed...)
	}
	if scope == backfillNeededByAll {
		needed, _, err := headsIssuesNeed(ctx, pool, backfillClosedIssues)
		if err != nil {
			return nil, nil, fmt.Errorf("list the merged commits that closed issues need: %w", err)
		}
		candidates = append(candidates, needed...)
	}
	places := map[string]int{}
	for _, h := range candidates {
		if place, held := places[h.key()]; held {
			listed[place].issues = append(listed[place].issues, h.issues...)
			listed[place].newestMerge = listed[place].newestMerge || h.newestMerge
			listed[place].mergedAt = h.mergedAt
			continue
		}
		places[h.key()] = len(listed)
		listed = append(listed, h)
	}
	for i := range listed {
		h := &listed[i]
		for _, issue := range openHeads[h.key()] {
			if h.open && !slices.Contains(h.issues, issue) {
				h.issues = append(h.issues, issue)
			}
		}
	}
	for _, h := range listed {
		owes, _, err := backfillOwed(ctx, pool, h, scope)
		if err != nil {
			return nil, nil, err
		}
		if owes {
			owed = append(owed, h)
		}
	}
	return owed, listed, nil
}

func storedHeads(ctx context.Context, pool *store.Pool, query string, args ...any) ([]backfillHead, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha, &h.open)
	})
}

// headsIssuesNeed asks the reader that an issue's results ask, so a pull request that is an issue's
// by a link alone counts here as it does there. It gives the newest commit that each issue merged in each
// repository, and for each head of an open pull request, by its key, the issues that it is of.
func headsIssuesNeed(ctx context.Context, pool *store.Pool, issues string) (merged []backfillHead, open map[string][]string, err error) {
	rows, err := pool.Query(ctx, issues)
	if err != nil {
		return nil, nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	attributor := delivery.NewAttributor()
	open = map[string][]string{}
	for _, key := range keys {
		attributed, err := attributor.HeadsAttributedTo(ctx, pool, key, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return nil, nil, err
		}
		inRepo := map[string][]delivery.AttributedHead{}
		for _, h := range attributed {
			if h.Open {
				head := backfillHead{repo: h.RowRepo(), sha: h.HeadSHA}
				open[head.key()] = append(open[head.key()], key)
			}
			repo := strings.ToLower(h.Repo)
			inRepo[repo] = append(inRepo[repo], h)
		}
		for _, repo := range slices.Sorted(maps.Keys(inRepo)) {
			if newest := delivery.NewestMergedHead(inRepo[repo]); newest >= 0 {
				h := inRepo[repo][newest]
				merged = append(merged, backfillHead{repo: h.Repo, sha: h.HeadSHA, newestMerge: true, issues: []string{key}, mergedAt: cmp.Or(h.MergedAt, h.EventAt)})
			}
		}
	}
	slices.SortStableFunc(merged, func(a, b backfillHead) int {
		return cmp.Or(b.mergedAt, &time.Time{}).Compare(*cmp.Or(a.mergedAt, &time.Time{}))
	})
	return merged, open, nil
}

// An old commit can read whole although only a suite that started after the activation is in its
// record: nothing tells the record of the older ones. A backfill's cover is the one proof.
func backfillOwed(ctx context.Context, pool *store.Pool, h backfillHead, scope backfillScope) (owed bool, head cievents.Head, err error) {
	head, err = cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, cievents.Head{}, err
	}
	if scope == backfillStatuses {
		return head.Known && !head.Whole(), head, nil
	}
	switch scope {
	case backfillNeededByAll:
		return !head.Covered, head, nil
	case backfillNeededByOpen:
		// It runs every hour, and the events bring all of a commit that began after the activation.
		mergedBefore := h.mergedAt == nil || head.ActivatedAt == nil || !h.mergedAt.After(*head.ActivatedAt)
		return !head.Covered && (!head.Known || mergedBefore || waitsForCover(head)), head, nil
	}
	return !head.Covered || !head.Whole(), head, nil
}

func waitsForCover(head cievents.Head) bool {
	return slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapHeadBeforeActivation || gap.Reason == cievents.GapBeforeActivation
	})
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
