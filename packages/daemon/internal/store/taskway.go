package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// TaskwayRun is a claim's newest run that was ordered with an agent program.
type TaskwayRun struct {
	Claim      claim.Token
	Generation uint64
}

// RecordTaskwayRun leaves the record of a newer run as it is.
func (s *Store) RecordTaskwayRun(ctx context.Context, run TaskwayRun, at time.Time) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into taskway_runs (claim_token, generation, recorded_at)
			values ($1, $2, $3)
			on conflict (claim_token) do update set generation = excluded.generation, recorded_at = excluded.recorded_at
			where taskway_runs.generation <= excluded.generation`,
			string(run.Claim), int64(run.Generation), at)
		return err
	})
	if err != nil {
		return fmt.Errorf("record run %d of %s with an agent program: %w", run.Generation, run.Claim, err)
	}
	return nil
}

func (s *Store) TaskwayRun(ctx context.Context, token claim.Token) (TaskwayRun, bool, error) {
	run := TaskwayRun{Claim: token}
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select generation from taskway_runs where claim_token = $1`, string(token)).
			Scan(&run.Generation)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskwayRun{}, false, nil
	}
	if err != nil {
		return TaskwayRun{}, false, fmt.Errorf("read the run of %s with an agent program: %w", token, err)
	}
	return run, true, nil
}

// SaveTurnEnd keeps the first record of a turn's end, and reports whether this call saved it.
func (s *Store) SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (saved bool, err error) {
	record, err := json.Marshal(ended.End)
	if err != nil {
		return false, fmt.Errorf("save the end of turn %s: %w", ended.End.Turn, err)
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into taskway_turn_ends (session, turn, claim_token, generation, number, record, recorded_at)
			values ($1, $2, $3, $4, $5, $6, $7) on conflict (session, turn) do nothing`,
			ended.Session, ended.End.Turn, string(token), int64(ended.Generation), int64(ended.End.Number), storetext.JSON(record), at)
		saved = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("save the end of turn %s of session %s: %w", ended.End.Turn, ended.Session, err)
	}
	return saved, nil
}
