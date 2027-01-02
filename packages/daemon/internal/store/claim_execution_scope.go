package store

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func recordClaimScopes(ctx context.Context, tx pgx.Tx, c supervise.Claim, stored storedClaim, over bool) error {
	if stored.locator != nil && !sameScopeLocator(stored.locator, c.Locator) {
		old := runtime.ExecutionScope{
			Claim: c.Token, Generation: executionGeneration(stored.locator, stored.generation),
			Project: stored.project, Issue: stored.issue, Tree: stored.tree, Locator: stored.locator,
		}
		if old.Generation != 0 {
			if err := RequestExecutionScopeStop(ctx, tx, old); err != nil {
				return err
			}
			if old.Locator.Tmux != nil && old.Generation == stored.generation && len(stored.bootTokenHash) == sha256.Size {
				if _, err := tx.Exec(ctx, `update execution_scopes set boot_token_hash = coalesce(boot_token_hash, $3)
					where claim_token = $1 and generation = $2 and ended_at is null`, old.Claim, old.Generation, stored.bootTokenHash); err != nil {
					return err
				}
			}
		}
	}
	if stored.locator == nil && stored.state == supervise.StateLaunching &&
		(c.Generation != stored.generation || c.Locator == nil && c.State != supervise.StateLaunching) {
		if _, err := tx.Exec(ctx, `update execution_scopes set stop_requested_at = now()
			where claim_token = $1 and generation = $2 and ended_at is null and stop_requested_at is null`,
			c.Token, stored.generation); err != nil {
			return err
		}
	}
	if over || c.Generation == 0 || c.Locator == nil &&
		(c.State != supervise.StateLaunching || !c.ProcessStartUnissued()) {
		return nil
	}
	return OpenExecutionScope(ctx, tx, runtime.ExecutionScope{
		Claim: c.Token, Generation: executionGeneration(c.Locator, c.Generation),
		Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: c.Locator,
	})
}

func executionGeneration(loc *runtime.Locator, fallback uint64) uint64 {
	if loc != nil {
		if loc.Sandbox != nil {
			return loc.Sandbox.Generation
		}
		if loc.Tmux != nil && loc.Tmux.Generation != 0 {
			return loc.Tmux.Generation
		}
	}
	return fallback
}

func recordScopedTaskEnds(ctx context.Context, tx pgx.Tx, scope runtime.ExecutionScope, proof runtime.ExecutionScopeEnd) error {
	if scope.Locator == nil {
		if scope.StartBinding == "" {
			return nil
		}
		end := report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: proof.At}
		payload := workerevent.TaskLaunchExecution{Execution: report.LaunchExecution{ScopeEnd: &end}}
		var owner string
		err := tx.QueryRow(ctx, `update task_agent_launches l set ended_at = coalesce(l.ended_at, $4),
			execution_ended_at = coalesce(l.execution_ended_at, $4), scope_end = $5::jsonb
			from task_issue_custody t where t.team_run = l.team_run and t.issue = $6
			  and l.claim_token = $1 and l.process_generation = $2 and l.binding_id::text = $3
			  and l.process_locator is null and l.session = '' and l.scope_end is null and l.execution_ended_at is null
			returning t.issue, l.issue, l.attempt::text, l.launch, l.team_run::text, l.binding_id::text`,
			scope.Claim, scope.Generation, scope.StartBinding, proof.At, end, scope.Issue).
			Scan(&owner, &payload.SourceIssue, &payload.Attempt, &payload.Launch, &payload.Execution.TeamRun, &payload.Execution.BindingID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return queueTaskLaunchExecution(ctx, tx, owner, payload)
	}
	rows, err := tx.Query(ctx, taskLaunchRows+`where l.claim_token = $1 and l.process_generation = $2
		and l.process_locator->>'incarnation' = $3 order by l.issue, l.task_key, l.attempt, l.launch for update`,
		scope.Claim, scope.Generation, scope.Locator.Incarnation)
	if err != nil {
		return err
	}
	launches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SavedTaskLaunch, error) {
		return readTaskLaunch(row)
	})
	if err != nil {
		return err
	}
	workerIssue, issueWorker := scope.Claim.Issue()
	for _, launch := range launches {
		if !sameScopeLocator(launch.ProcessLocator, scope.Locator) {
			continue
		}
		if !launch.Settled || issueWorker && workerIssue != launch.Issue {
			_, err := tx.Exec(ctx, `update task_agent_launches set ended_at = coalesce(ended_at, $5)
				where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid`,
				launch.Issue, launch.Attempt, launch.Launch, launch.BindingID, proof.At)
			if err != nil {
				return err
			}
		}
		if err := recordTaskExecutionEnd(ctx, tx, scope.Claim, launch.Session, scope.Generation, scope.Locator.Incarnation, proof.At); err != nil {
			return err
		}
		if err := recordOutsideTaskScopeEnd(ctx, tx, launch, launch.Session, proof.At); err != nil {
			return err
		}
	}
	return nil
}

// ReadExecutionScope reads the known identity and end of one generation without using the current claim locator.
func (s *Store) ReadExecutionScope(ctx context.Context, token claim.Token, generation uint64) (runtime.ExecutionScope, bool, error) {
	scope, err := ReadOnly(ctx, s.pool, "read execution scope", func(ctx context.Context, tx pgx.Tx) (runtime.ExecutionScope, error) {
		row := tx.QueryRow(ctx, `select `+executionScopeColumns+` from execution_scopes
			where claim_token = $1 and generation = $2`, token, generation)
		return scanExecutionScope(row)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return runtime.ExecutionScope{}, false, nil
	}
	return scope, err == nil, err
}

func (s *Store) TmuxScopeByStopBootToken(ctx context.Context, project string, hash []byte) (claim.Token, uint64, bool, error) {
	type stopped struct {
		claim      claim.Token
		generation uint64
	}
	scope, err := ReadOnly(ctx, s.pool, "read tmux Stop scope by boot token", func(ctx context.Context, tx pgx.Tx) (stopped, error) {
		var scope stopped
		err := tx.QueryRow(ctx, `select claim_token, generation from execution_scopes
			where boot_token_hash = $1 and project = $2 and stop_requested_at is not null and ended_at is null
			  and locator->>'runtime' = 'tmux'`, hash, project).Scan(&scope.claim, &scope.generation)
		return scope, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	return scope.claim, scope.generation, err == nil, err
}
