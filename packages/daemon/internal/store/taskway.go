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
	"github.com/sjawhar/legion/daemon/internal/treelock"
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

// TaskwayRuns reads the newest run with an agent program of each of these claims that has one.
func (s *Store) TaskwayRuns(ctx context.Context, tokens []claim.Token) (map[claim.Token]TaskwayRun, error) {
	return ReadOnly(ctx, s.pool, "read the runs with an agent program", func(ctx context.Context, tx pgx.Tx) (map[claim.Token]TaskwayRun, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select claim_token, generation from taskway_runs where claim_token = any($1)`, tokens)
		if err != nil {
			return nil, err
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TaskwayRun])
		if err != nil {
			return nil, err
		}
		runs := make(map[claim.Token]TaskwayRun, len(found))
		for _, run := range found {
			runs[run.Claim] = run
		}
		return runs, nil
	})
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

// TurnEndOf reads the saved end of a turn of a session, or its newest one when turn is empty.
func (s *Store) TurnEndOf(ctx context.Context, session, turn string) (end shimwire.LauncherTurnEnd, found bool, err error) {
	record, err := ReadOnly(ctx, s.pool, "read the end of a turn", func(ctx context.Context, tx pgx.Tx) (record []byte, err error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		err = tx.QueryRow(ctx, `select record from taskway_turn_ends where session = $1 and
			case when $2 = '' then not coalesce((record->>'compaction')::boolean, false) else turn = $2 end
			order by recorded_at desc, number desc limit 1`, session, turn).Scan(&record)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return record, err
	})
	if err != nil || record == nil {
		return end, false, err
	}
	if err := json.Unmarshal(record, &end); err != nil {
		return end, false, fmt.Errorf("read the end of turn %q of session %s: %w", turn, session, err)
	}
	return end, true, nil
}

// AskedForReport keeps the end of a turn after which the agent of a launch is asked for its report. An
// attempt keeps the first one, and the answer is whether that is this turn. still is called last, and
// after its error nothing is kept.
func (s *Store) AskedForReport(ctx context.Context, launch claim.TaskLaunch, turn string, still func() error) (asked bool, err error) {
	const source = "task-report-asked"
	attempt := launch.Issue + "/" + launch.Attempt
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, source, attempt)
		if err != nil {
			return err
		}
		if asked = tag.RowsAffected() == 1; asked {
			_, err = tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2)`, source, attempt+"/"+turn)
		} else {
			err = tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
				source, attempt+"/"+turn).Scan(&asked)
		}
		if err != nil {
			return err
		}
		return still()
	})
	if err != nil {
		return false, fmt.Errorf("keep that the agent of attempt %s is asked for its report: %w", attempt, err)
	}
	return asked, nil
}
