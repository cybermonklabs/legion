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
	record, err := json.Marshal(ended.End)
	if err != nil {
		return false, fmt.Errorf("save the end of turn %s: %w", ended.End.Turn, err)
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into taskway_turn_ends (session, turn, claim_token, generation, number, record, recorded_at)
			values ($1, $2, $3, $4, $5, $6, $7) on conflict (session, turn) do nothing`,
			ended.Session, ended.End.Turn, string(token), int64(ended.Generation), int64(ended.End.Number), storetext.JSON(record), at)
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

// FailedRunOf names the run of failed turns that this failed turn of the agent belongs to, by its session and the number of
// the last turn there that ended the run before: one that completed after it asked the model, or that a person stopped.
// Each turn of one run gives the same name. It is an error when the end of the turn is not saved.
func FailedRunOf(ctx context.Context, tx pgx.Tx, token claim.Token, turn string) (string, error) {
	var session string
	var since int64
	if err := tx.QueryRow(ctx, `select own.session, coalesce((select max(before.number) from taskway_turn_ends before
			where before.session = own.session and before.number < own.number and (before.record->>'reason' = 'stopped'
				or before.record->>'reason' = 'completed' and before.record->'unasked' is distinct from 'true'::jsonb)), 0)
		from taskway_turn_ends own where own.claim_token = $1 and own.turn = $2`, string(token), turn).Scan(&session, &since); err != nil {
		return "", fmt.Errorf("read the run of failed turns of turn %s of %s: %w", turn, token, err)
	}
	return fmt.Sprintf("%s/%d", session, since), nil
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
