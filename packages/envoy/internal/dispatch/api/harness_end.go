package api

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
)

// HarnessSessions controls feature sessions. Only Close can request terminal cleanup.
type HarnessSessions = legionsession.Client

func (s *server) requestHarnessRunEnd(ctx context.Context, run uuid.UUID, reason string) error {
	_, err := s.deps.Store.Pool.Exec(ctx, `select record_harness_run_end($1,$2)`, run, reason)
	return err
}

func (s *server) sweepHarnessRunEnds(ctx context.Context) error {
	if s.deps.HarnessSessions == nil {
		return nil
	}
	if _, err := s.deps.Store.Pool.Exec(ctx, `select record_harness_run_end(id,'deadline')
		from (select id from harness_runs where state='open' and ends_at <= clock_timestamp() order by ends_at,id limit 4) expired`); err != nil {
		return err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `with due as (
		select id from harness_runs where end_state='pending' and end_retry_at <= clock_timestamp()
		order by end_retry_at,id limit 4 for update skip locked
	)
	update harness_runs r set end_retry_at=clock_timestamp()+interval '10 seconds'
	from due where r.id=due.id returning r.id,r.starts`)
	if err != nil {
		return err
	}
	type owed struct {
		Run    uuid.UUID
		Starts int
	}
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owed])
	if err != nil {
		return err
	}
	for _, item := range pending {
		one, cancel := context.WithTimeout(ctx, 2*time.Second)
		end, err := s.confirmHarnessRunEnd(one, item.Run, item.Starts)
		cancel()
		if err != nil {
			s.log().Warn("dispatch: a harness session is still owed Close", "run", item.Run, "error", err)
		}
		if _, updateErr := s.deps.Store.Pool.Exec(ctx, `update harness_runs set
			end_request_seq=coalesce($2,end_request_seq), end_completed_seq=coalesce($3,end_completed_seq),
			end_state=case when $4 then 'confirmed' else 'pending' end
			where id=$1 and end_state='pending'`, item.Run, end.request, end.completed, end.confirmed); updateErr != nil {
			return updateErr
		}
	}
	return nil
}

type harnessEndProgress struct {
	request, completed *int64
	confirmed          bool
}

func (s *server) confirmHarnessRunEnd(ctx context.Context, run uuid.UUID, starts int) (harnessEndProgress, error) {
	root, err := s.lookupHarnessRunSession(ctx, run)
	if errors.Is(err, pgx.ErrNoRows) {
		// A committed attempt can still have Start in flight; absence does not
		// prove another process will not commit that root after this read.
		return harnessEndProgress{confirmed: starts == 0}, nil
	}
	if err != nil {
		return harnessEndProgress{}, err
	}
	delivery := "run-end:" + run.String()
	readProgress := func() (harnessEndProgress, error) {
		var progress harnessEndProgress
		err := s.deps.HarnessReader.QueryRow(ctx, `select
			(select seq from events where session_id=$1 and delivery_id=$2 and kind='close_requested'),
			(select seq from events where session_id=$1 and kind='session_ended' order by seq desc limit 1)`, root.ID, delivery).
			Scan(&progress.request, &progress.completed)
		progress.confirmed = progress.completed != nil
		return progress, err
	}
	progress, err := readProgress()
	if err != nil || progress.confirmed || progress.request != nil {
		return progress, err
	}
	if err := s.deps.HarnessSessions.Close(ctx, root.ID, delivery); err != nil {
		return progress, err
	}
	return readProgress()
}
