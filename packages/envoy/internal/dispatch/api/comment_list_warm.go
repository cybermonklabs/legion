package api

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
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
}

var commentListWarm = commentListWarmPlan{active: 7 * 24 * time.Hour, minComments: 10, lists: 200, spread: 30 * time.Second}

// warmCommentLists builds and keeps, one at a time, the list a browser reads (display trees, no
// ?artifact= scope) of each issue that plan counts: an event within plan.active and at least
// plan.minComments comments, the largest first, up to plan.lists of them, while the kept lists
// hold less than three quarters of their bound. After each build it waits as long as the build
// took, so it holds at most half of one connection. It builds what a read would build
// (commentListAnswer), so the next read of the list builds from the kept one. No request names a
// reader here, so it builds as everyReader: the first read of each reader builds again only the
// rows whose documents another reader may read otherwise (updateCommentList). It waits and reads
// the time on the server's clock. It stops when ctx ends; a list it could not build is logged and
// left to its first read.
//
// The candidates are read once a start, over the issues heap, which a scan reads whole in less than
// any index of events reads a week of events.
func (s *server) warmCommentLists(ctx context.Context, plan commentListWarmPlan) {
	if s.commentLists == nil || s.deps.Store == nil {
		return
	}
	clock := s.clock()
	if plan.spread > 0 && clock.Sleep(ctx, rand.N(plan.spread)) != nil {
		return
	}
	started := clock.Now()
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.key from issues i
		cross join lateral (select count(*) as comments from comments c where c.issue_key = i.key) counted
		where i.last_event_at > $1 and counted.comments >= $2
		order by counted.comments desc, i.key
		limit $3
	`, started.Add(-plan.active), plan.minComments, plan.lists)
	if err != nil {
		slog.Warn("dispatch: the comment lists to warm were not read", "error", err)
		return
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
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
			_, err = s.commentListAnswer(ctx, everyReader, owner, "", key, true, basis)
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
