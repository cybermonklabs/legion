package api

import (
	"cmp"
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"
)

// A server keeps its comment lists in memory alone (commentListCache), so on a process that has
// just started, the first read of each list builds it whole, from a database whose pages for it
// are cold: on a large issue that read takes seconds. warmCommentLists moves those builds off a
// reader's path, to the start of the process.

// commentListWarmPlan is which lists a starting server builds, and how fast.
type commentListWarmPlan struct {
	// active is how recent an issue's newest event must be for its list to count.
	active time.Duration
	// minComments is the fewest comments an issue holds for its list to count: a smaller list
	// builds fast enough on its first read.
	minComments int
	// lists is the most lists one start builds.
	lists int
	// spread bounds the random wait before the first build, so that the processes a deploy
	// starts together do not build at once.
	spread time.Duration
	// window is the most issues one statement of the count examines (commentListWarmWindow); zero
	// examines commentListWarm's.
	window int
}

// commentListWarm's window of 1,000 issues read at most 474 pages over the expert-press census's
// 16,371 issues and their comments, with every buffer of the database emptied before each window,
// 0.33 s at the 0.687 ms per page read Cloud SQL took in production; one statement over every
// issue read 51,583, 35 s.
var commentListWarm = commentListWarmPlan{active: 7 * 24 * time.Hour, minComments: 10, lists: 200, spread: 30 * time.Second, window: 1000}

// commentListWarmWindow is one window of the count warmCommentLists reads its candidates from: the
// first $3 issues in key order after the key $1, each with how many comments it holds where its
// newest event is after $2, and null where it is not. The window's keys are one range of keys, so
// its comments are counted in one scan of that range of the index of comments by issue, rather
// than in a scan of the index for each issue.
const commentListWarmWindow = `
	with win as (
		select i.key, i.last_event_at from issues i where i.key > $1 order by i.key limit $3
	)
	select w.key, case when w.last_event_at > $2 then coalesce(counted.comments, 0) end
	from win w
	left join (
		select c.issue_key, count(*) as comments from comments c
		where c.issue_key >= (select min(v.key) from win v) and c.issue_key <= (select max(v.key) from win v)
		group by c.issue_key
	) counted on counted.issue_key = w.key
	order by w.key
`

// warmCommentLists builds and keeps, one at a time, the list a browser reads (display trees, no
// ?artifact= scope) of each issue that plan counts: an event within plan.active and at least
// plan.minComments comments, the largest first, up to plan.lists of them, while the kept lists
// hold less than three quarters of their bound. After each build it waits as long as the build
// took, so it holds at most half of one connection. It builds what a read would build
// (commentListAnswer), so the next read of the list builds from the kept one. It waits and reads
// the time on the server's clock. It stops when ctx ends; a list it could not build is logged and
// left to its first read.
func (s *server) warmCommentLists(ctx context.Context, plan commentListWarmPlan) {
	if s.commentLists == nil || s.deps.Store == nil {
		return
	}
	clock := s.clock()
	if plan.spread > 0 && clock.Sleep(ctx, rand.N(plan.spread)) != nil {
		return
	}
	started := clock.Now()
	keys, err := s.commentListsToWarm(ctx, plan, started.Add(-plan.active))
	if err != nil {
		slog.Warn("dispatch: the comment lists to warm were not read", "error", err)
		return
	}
	warmed := 0
	for _, key := range keys {
		if s.commentLists.nearlyFull() {
			break
		}
		built := clock.Now()
		owner := issueOwner(key)
		basis, err := s.readCommentListBasis(ctx, owner)
		if err == nil {
			_, err = s.commentListAnswer(ctx, owner, "", key, true, basis)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("dispatch: a comment list was not warmed", "issue", key, "error", err)
			continue
		}
		warmed++
		if clock.Sleep(ctx, clock.Now().Sub(built)) != nil {
			return
		}
	}
	slog.Info("dispatch: warmed comment lists", "lists", warmed, "counted", len(keys), "elapsed_ms", clock.Now().Sub(started).Milliseconds())
}

// commentListsToWarm is the keys of the issues whose newest event is after since and that hold at
// least plan.minComments comments, the most comments first and then in key order, up to plan.lists
// of them. It reads every issue once, plan.window issues a statement (commentListWarmWindow), each
// its own transaction, which the server's cold start judges: one statement over every issue would
// read the comments of all of them in one transaction.
func (s *server) commentListsToWarm(ctx context.Context, plan commentListWarmPlan, since time.Time) ([]string, error) {
	type candidate struct {
		key      string
		comments int64
		// at is the issue's place in key order, as the database orders keys.
		at int
	}
	window := cmp.Or(plan.window, commentListWarm.window)
	var largest []candidate
	after, at := "", 0
	for {
		rows, err := s.deps.Store.Pool.Query(ctx, commentListWarmWindow, after, since, window)
		if err != nil {
			return nil, err
		}
		examined := 0
		for rows.Next() {
			var key string
			var comments *int64
			if err := rows.Scan(&key, &comments); err != nil {
				rows.Close()
				return nil, err
			}
			if comments != nil && *comments >= int64(plan.minComments) {
				largest = append(largest, candidate{key: key, comments: *comments, at: at})
			}
			after = key
			at++
			examined++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		slices.SortFunc(largest, func(a, b candidate) int {
			return cmp.Or(cmp.Compare(b.comments, a.comments), cmp.Compare(a.at, b.at))
		})
		largest = largest[:min(len(largest), plan.lists)]
		if examined < window {
			break
		}
	}
	keys := make([]string, len(largest))
	for index, chosen := range largest {
		keys[index] = chosen.key
	}
	return keys, nil
}
