package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) resumeHarnessRewrites(ctx context.Context) error {
	if s.deps.HarnessSessions == nil {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select w.ask_id::text,w.run::text,w.started_at,w.asked_by,coalesce(w.instructions,'')
		from ask_rewrites w join harness_runs h on h.id=w.run join asks a on a.id=w.ask_id
		where h.kind='rewrite' and h.state='open' and h.ends_at > clock_timestamp() and a.state='open'
		and ((h.consumer is null and w.started_at < clock_timestamp() - interval '10 seconds')
			or h.consumer_expires_at <= clock_timestamp())
		and (w.state='rewriting' or (w.state='rewritten' and w.refined_at is null))
		order by w.started_at,w.run limit $1`, s.sweepBatchSize())
	if err != nil {
		return err
	}
	type recoverable struct {
		Ask, Run     string
		Started      time.Time
		Person       model.Actor
		Instructions string
	}
	batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recoverable])
	if err != nil {
		return err
	}
	for _, item := range batch {
		run := askRewriteRun{askID: item.Ask, run: item.Run, started: item.Started, person: item.Person, instructions: item.Instructions}
		s.detached.Go(func() { s.runHarnessAskRewrite(s.postContext(), run) })
	}
	return nil
}
