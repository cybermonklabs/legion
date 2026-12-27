package api

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	ctx = store.WithSystemWork(ctx)
	clock := s.clock()
	if plan.spread > 0 && clock.Sleep(ctx, rand.N(plan.spread)) != nil {
		return
	}
	started := clock.Now()
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.key from issues i
		join projects p on p.key = i.project_key and p.visibility = 'public'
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
		reader := s.commentListWarmReader(ctx)
		owner := issueOwner(key)
		basis, err := s.readCommentListBasis(reader, owner)
		if err == nil {
			_, err = s.commentListAnswer(reader, everyReader, owner, "", key, true, basis)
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

// commentListWarmReader reads as a credential that names no person. It sees every public project,
// so while none is private it builds the list that every full member reads.
func (s *server) commentListWarmReader(ctx context.Context) context.Context {
	return s.requestContext(withRequestViewer(ctx, model.Actor{Credential: &model.Credential{}}))
}
