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
func (s *Store) TurnEndOf(ctx context.Context, session, turn string) (ended shimwire.LauncherTurnEnded, found bool, err error) {
	var generation int64
	record, err := ReadOnly(ctx, s.pool, "read the end of a turn", func(ctx context.Context, tx pgx.Tx) (record []byte, err error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		err = tx.QueryRow(ctx, `select record, generation from taskway_turn_ends where session = $1 and
			case when $2 = '' then not coalesce((record->>'compaction')::boolean, false) else turn = $2 end
			order by recorded_at desc, number desc limit 1`, session, turn).Scan(&record, &generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return record, err
	})
	if err != nil || record == nil {
		return ended, false, err
	}
	ended.Session, ended.Generation = session, uint64(generation)
	if err := json.Unmarshal(record, &ended.End); err != nil {
		return ended, false, fmt.Errorf("read the end of turn %q of session %s: %w", turn, session, err)
	}
	return ended, true, nil
}

const (
	takenWait       = "saved-wait"
	takenOwnJobWait = "saved-wait-own-job"
)

// TakenWait is a wait that an agent saved in a turn that has ended, and that Dispatch took.
// Turn is the number of that turn.
type TakenWait struct {
	Turn   uint64
	OwnJob bool
}

// KeepTakenWait keeps that Dispatch took the wait of an agent, and whether the agent waits for a job of its own.
func (s *Store) KeepTakenWait(ctx context.Context, id string, ownJob bool) error {
	source := takenWait
	if ownJob {
		source = takenOwnJobWait
	}
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, source, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("keep that Dispatch took the wait %s: %w", id, err)
	}
	return nil
}

// TakenWaits reads the waits that Dispatch took from the ended turns of a session, by their IDs.
func (s *Store) TakenWaits(ctx context.Context, session string) (map[string]TakenWait, error) {
	return ReadOnly(ctx, s.pool, "read the waits of a session", func(ctx context.Context, tx pgx.Tx) (map[string]TakenWait, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select taken.event_id, ended.number, taken.source = $2 from taskway_turn_ends ended
			cross join lateral jsonb_array_elements_text(ended.record->'saved') as saved(key)
			join processed_events taken on taken.source in ($2, $3) and taken.event_id = saved.key
			where ended.session = $1`, session, takenOwnJobWait, takenWait)
		if err != nil {
			return nil, err
		}
		waits := map[string]TakenWait{}
		var id string
		var turn int64
		var ownJob bool
		_, err = pgx.ForEachRow(rows, []any{&id, &turn, &ownJob}, func() error {
			waits[id] = TakenWait{Turn: uint64(turn), OwnJob: ownJob}
			return nil
		})
		return waits, err
	})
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
