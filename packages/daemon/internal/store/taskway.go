package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// TaskwayRun is a claim's newest run that was ordered with an agent program. Begun is the launch that the
// newest end of a turn on a task names, and empty when no turn of the run worked on one.
type TaskwayRun struct {
	Claim      claim.Token
	Generation uint64
	Begun      claim.TaskLaunch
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
		rows, err := tx.Query(ctx, `select r.claim_token, r.generation, coalesce((
				select e.record->'launches'->0 from taskway_turn_ends e
				where e.claim_token = r.claim_token and e.generation = r.generation and e.record->'launches'->0 is not null
				order by e.number desc limit 1), '{}')
			from taskway_runs r where r.claim_token = any($1)`, tokens)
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

// SaveTurnEnd keeps the first record of a turn's end, and reports whether this call saved it. Each task
// that the turn worked on gets the model.
func (s *Store) SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (saved bool, err error) {
	return s.saveTurnEnd(ctx, token, ended, at, false)
}

// SaveCapacityTurnEnd keeps the already authenticated capacity report in the same
// record as the turn. A replay never changes the original receipt.
func (s *Store) SaveCapacityTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	return s.saveTurnEnd(ctx, token, ended, at, true)
}

func (s *Store) saveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time, capacity bool) (saved bool, err error) {
	record, err := json.Marshal(ended.End)
	if err != nil {
		return false, fmt.Errorf("save the end of turn %s: %w", ended.End.Turn, err)
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into taskway_turn_ends (session, turn, claim_token, generation, number, record, recorded_at, capacity_refusal)
			values ($1, $2, $3, $4, $5, $6, $7, nullif($8, false)) on conflict (session, turn) do nothing`,
			ended.Session, ended.End.Turn, string(token), int64(ended.Generation), int64(ended.End.Number), storetext.JSON(record), at, capacity)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		saved = true
		for _, launch := range ended.End.Launches {
			if err := recordTurnModel(ctx, tx, token, launch, ended.End.Model); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("save the end of turn %s of session %s: %w", ended.End.Turn, ended.Session, err)
	}
	return saved, nil
}

// CapacityTurnEnd is the capacity evidence kept with a turn's first receipt.
type CapacityTurnEnd struct {
	Claim string
	Code  string
	At    time.Time
}

// CapacityTurnEnds reads the reports still usable when a project's pacer starts.
func (s *Store) CapacityTurnEnds(ctx context.Context, project string, since time.Time) ([]CapacityTurnEnd, error) {
	return ReadOnly(ctx, s.pool, "recover the provider capacity reports", func(ctx context.Context, tx pgx.Tx) ([]CapacityTurnEnd, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select e.claim_token, e.record->'error'->>'code', e.recorded_at
			from taskway_turn_ends e join claims c on c.token = e.claim_token
			where c.project = $1 and e.capacity_refusal and e.recorded_at >= $2
			order by e.recorded_at, e.session, e.number`, project, since)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[CapacityTurnEnd])
	})
}

// recordTurnModel writes the model of a turn to a launch that the turn worked on, when that launch has
// none yet, and queues it for Dispatch.
func recordTurnModel(ctx context.Context, tx pgx.Tx, worker claim.Token, launch shimwire.LauncherTaskLaunch, model string) error {
	if !steprecord.AgentTextHolds(model) {
		return nil
	}
	var teamIssue, team string
	err := tx.QueryRow(ctx, `update task_agent_launches l set execution_model = $4
		from task_issue_custody t where l.team_run = t.team_run and l.issue = $1
		  and l.binding_id::text = $2 and l.claim_token = $3 and l.execution_model is null
		returning t.issue, l.team_run::text`, launch.Issue, launch.BindingID, string(worker), model).Scan(&teamIssue, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return queueTaskLaunchExecution(ctx, tx, teamIssue, workerevent.TaskLaunchExecution{SourceIssue: launch.Issue, Attempt: launch.Attempt,
		Launch: launch.Launch, Execution: report.LaunchExecution{BindingID: launch.BindingID, TeamRun: team, ExecutionModel: &model}})
}

// TurnStartedAfterRequest says whether a turn of the session has started since the turn in which the agent saved the report
// or wait with this key. running is the turn that runs now, or empty. A compaction is no such turn, and neither is one that
// asked the model nothing, such as a command that Claude Code answers itself: the agent heard nothing of it. A caller leaves
// both out of running. A turn that a person stopped counts, and its end never says that it asked nothing. A launcher of an
// earlier release never says it, so each of its turns counts. The answer is false while the end of the request's own turn is
// not saved.
func TurnStartedAfterRequest(ctx context.Context, pool *Pool, session, key, running string) (bool, error) {
	return ReadOnly(ctx, pool, "read whether a turn has started since a saved request", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return false, err
		}
		var started bool
		err := tx.QueryRow(ctx, `select exists (select 1 from taskway_turn_ends own where own.session = $1 and own.record->'saved' ? $2
			and ($3 <> '' and not exists (select 1 from taskway_turn_ends ended where ended.session = $1 and ended.turn = $3)
				or exists (select 1 from taskway_turn_ends later where later.session = $1 and later.number > own.number
					and later.record->'compaction' is distinct from 'true'::jsonb and later.record->'unasked' is distinct from 'true'::jsonb)))`, session, key, running).Scan(&started)
		return started, err
	})
}
