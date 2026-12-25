package api

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

type commentListWarmPlan struct {
	active      time.Duration
	minComments int
	lists       int
	spread      time.Duration
}

var commentListWarm = commentListWarmPlan{active: 7 * 24 * time.Hour, minComments: 10, lists: 200, spread: 30 * time.Second}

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
		err := s.warmIssueCommentAnswers(ctx, key)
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

func (s *server) warmIssueCommentAnswers(ctx context.Context, issue string) error {
	owner := issueOwner(issue)
	basis, err := s.readCommentListBasis(ctx, owner)
	if err != nil {
		return err
	}
	plain, err := s.commentListAnswer(ctx, owner, "", issue, false, basis)
	if err != nil || !basis.keeps() {
		return err
	}

	page := threadPage{limit: contracts.DefaultThreadPageLimit, person: "in"}
	threads, err := s.readCommentThreadPage(ctx, issue, "", page, true)
	if err != nil {
		return err
	}
	encoded, err := encodeListAnswer(threads)
	if err != nil {
		return err
	}
	key := listAnswerKey{route: commentListRoute, owner: issue, gzip: true}
	if len(encoded) >= compressibleMinimum {
		compressed, err := gzipListAnswer(encoded)
		if err != nil {
			return err
		}
		key.etag = s.commentListETag(owner, "", basis, true, &page)
		s.listAnswers.keep(key, compressed)
	}

	outline, err := s.updateCommentList(ctx, plain, owner, "", true, true)
	if err != nil {
		return err
	}
	if outline.size >= compressibleMinimum {
		key.etag = s.commentListETag(owner, "", basis, true, nil)
		s.listAnswers.keep(key, outline.gzipped())
	}
	return nil
}
