package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// SessionTuplesPollInterval is the idle interval of the persistent session tuple worker.
const SessionTuplesPollInterval = time.Second

const sessionTuplesPaced = `not ` + MayHideSQL

// DrainSessionTuplesInBackground drains marked sessions. While row security is off and nobody is a limited member it takes turns with the key fill: it
// begins once the fill has reached its last table, graph_tuples, or ended, it stops while the fill is paused, and it calls
// wait after each step and rests as long, and at least a third of the step's time, with the workers of every other process. A watch of the fill that has ended stops it too, but only while a fill is left to do, since a
// session can be marked long after that. The fill writes no batch of that table while a mark is left, so one pace holds
// both. A step writes each tuple of its session, and the fill passes over one that has its key, so together they write a
// tuple once. Row security that is on, or a limited member, ends both the waiting and the pace. A private project alone
// ends neither, since the server's own checks hide it and no answer reads the keys while row security is off.
// While it keeps the pace a step also takes its turn with the batches of the fill and gives way to a migration
// (takeBatchTurn). The caller runs another pass at SessionTuplesPollInterval.
func (s *Store) DrainSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait KeyFillWait) error {
	ctx = WithSystemWork(ctx)
	var after *string
	for {
		var session string
		err := s.Pool.QueryRow(ctx, `select session_id from public.session_tuple_marks where ($1::text is null or session_id > $1) order by session_id limit 1`, after).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read a session tuple mark: %w", err)
		}
		steps := keyFillSteps()
		for {
			var paced, fills bool
			var duty float64
			var walBytesPerSecond int64
			var start string
			if err := s.Pool.QueryRow(ctx, `select `+sessionTuplesPaced+`,
				coalesce(not control.paused, false) and exists (select from public.key_fills where table_name = $2 and started_at is not null)
					and (not `+keyFillUnwatched+` or not exists (select `+fromKeyFillStepsLeft+`)),
				coalesce(control.duty, 1), coalesce(control.wal_bytes_per_second, 1), pg_current_wal_insert_lsn()::text
				from (select) one left join public.key_fill_control control on true`, steps, filledLast).
				Scan(&paced, &fills, &duty, &walBytesPerSecond, &start); err != nil {
				return fmt.Errorf("read whether the key fill lets a session tuple step begin: %w", err)
			}
			if paced && !fills {
				return nil
			}
			turn := ""
			if paced {
				turn = s.sessionTuplesTurn()
			}
			began := c.Now()
			state, stepErr := s.stepSessionTuples(ctx, session, turn)
			elapsed := c.Now().Sub(began)
			var walBytes int64
			if err := s.Pool.QueryRow(ctx, `select `+sessionTuplesPaced+`,
				pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&paced, &walBytes); err != nil {
				return errors.Join(stepErr, err)
			}
			if paced {
				pause := restAfter(elapsed, wait(duty, walBytesPerSecond, elapsed, walBytes))
				if err := s.restForAll(ctx, turn, pause, stepErr); err != nil {
					return errors.Join(stepErr, err)
				}
				if err := c.Sleep(ctx, pause); err != nil {
					return errors.Join(stepErr, err)
				}
			}
			again, stepErr := s.awaitTurn(ctx, c, stepErr)
			if again && stepErr != nil {
				return stepErr
			}
			if again {
				continue
			}
			if stepErr != nil {
				log.Warn("dispatch: session tuple step failed", "session", session, "error", stepErr)
				break
			}
			if !state.Marked {
				break
			}
		}
		after = &session
	}
}

// RunSessionTuplesInBackground checks for marks at a fixed interval until ctx ends.
// It requires no process-wide lease: each step locks its mark.
func (s *Store) RunSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait KeyFillWait) {
	for ctx.Err() == nil {
		if err := s.DrainSessionTuplesInBackground(ctx, log, c, wait); err != nil && ctx.Err() == nil {
			log.Error("dispatch: session tuple walk failed", "error", err)
		}
		if c.Sleep(ctx, SessionTuplesPollInterval) != nil {
			return
		}
	}
}
