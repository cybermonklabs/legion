package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// CaptureTaskStopTargets records the exact scopes selected by one committed Dispatch Stop.
// A later snapshot may supply missing bindings, but it cannot add legacy claims from a newer run.
func CaptureTaskStopTargets(ctx context.Context, tx pgx.Tx, project, issue string, event, sequence int64, bindings *[]string) error {
	var readmitted int64
	if err := tx.QueryRow(ctx, `select readmitted_seq from issues where key = $1 for update`, issue).Scan(&readmitted); err != nil {
		return err
	}
	inserted, err := tx.Exec(ctx, `insert into task_stop_cuts(issue, stop_event, bindings_captured)
		values ($1, $2, $3) on conflict do nothing`, issue, event, bindings != nil)
	if err != nil {
		return err
	}
	first := inserted.RowsAffected() != 0
	if !first {
		if bindings == nil {
			return nil
		}
		captured, err := tx.Exec(ctx, `update task_stop_cuts set bindings_captured = true
			where issue = $1 and stop_event = $2 and not bindings_captured`, issue, event)
		if err != nil || captured.RowsAffected() == 0 {
			return err
		}
	}
	var ids []string
	if bindings != nil {
		ids = *bindings
	}
	if _, err := tx.Exec(ctx, `select c.token from claims c where c.project = $1
		and (c.issue = $2 or exists (select from task_agent_launches l where l.claim_token = c.token and l.binding_id = any($3::text[]::uuid[])))
		order by c.token for update`, project, issue, ids); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `with targets(token, generation, locator, tree) as (
			select l.claim_token, l.process_generation, l.process_locator, coalesce(c.tree, i.tree)
			from task_agent_launches l join task_issue_custody t on t.team_run = l.team_run
			join issues i on i.key = t.issue left join claims c on c.token = l.claim_token
			where t.issue = $1 and l.binding_id = any($3::text[]::uuid[]) and l.process_generation > 0
			union all
			select s.claim_token, s.generation, s.locator, s.tree
			from execution_scopes s where s.issue = $1 and s.project = $2 and s.start_binding = any($3::text[])
			union all
			select c.token, c.generation, null::jsonb, c.tree
			from claims c
			where c.issue = $1 and c.project = $2 and $4 and c.generation > 0
				and nullif(c.locator, 'null'::jsonb) is null and c.state = 'launching'
				and not exists (select from task_agent_launches l where l.claim_token = c.token
					and l.process_generation = c.generation and l.binding_id is not null)
		)
		select distinct on (t.token, t.generation) t.token, t.generation,
			coalesce(s.project, $2), coalesce(s.issue, $1), coalesce(s.tree, t.tree),
			coalesce(s.start_binding::text, ''), coalesce(s.locator, t.locator), s.issued_at, s.ended_at
		from targets t left join execution_scopes s on s.claim_token = t.token and s.generation = t.generation
		order by t.token, t.generation, t.locator is null`, issue, project, ids, first && readmitted <= sequence)
	if err != nil {
		return err
	}
	scopes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runtime.ExecutionScope, error) {
		var scope runtime.ExecutionScope
		var issued, ended sql.NullTime
		err := row.Scan(&scope.Claim, &scope.Generation, &scope.Project, &scope.Issue, &scope.Tree,
			&scope.StartBinding, &scope.Locator, &issued, &ended)
		scope.IssuedAt, scope.EndedAt = issued.Time, ended.Time
		return scope, err
	})
	if err != nil {
		return err
	}
	if first && readmitted <= sequence {
		legacy, err := unresolvedLegacyStopScopes(ctx, tx, issue, project)
		if err != nil {
			return err
		}
		scopes = append(scopes, legacy...)
	}
	for _, scope := range scopes {
		if _, err := tx.Exec(ctx, `insert into task_stop_cut_scopes(issue, stop_event, claim_token, process_generation)
			values ($1, $2, $3, $4) on conflict do nothing`, issue, event, scope.Claim, scope.Generation); err != nil {
			return err
		}
		if !scope.EndedAt.IsZero() {
			continue
		}
		if err := RequestExecutionScopeStop(ctx, tx, scope); err != nil {
			return err
		}
		if scope.StartBinding != "" && scope.IssuedAt.IsZero() && scope.Locator == nil {
			if err := ResolveExecutionScope(ctx, tx, runtime.ExecutionScopeEnd{
				Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
				Kind: runtime.ScopeSealedNoStart, At: time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func unresolvedLegacyStopScopes(ctx context.Context, tx pgx.Tx, issue, project string) ([]runtime.ExecutionScope, error) {
	unresolved, err := UnresolvedIssueScopes(ctx, tx, project, issue)
	if err != nil || len(unresolved) == 0 {
		return unresolved, err
	}
	type identity struct {
		token claim.Token
		gen   uint64
	}
	rows, err := tx.Query(ctx, `select l.claim_token, l.process_generation from task_agent_launches l
		join claims c on c.token = l.claim_token where c.issue = $1 and c.project = $2
		and l.binding_id is not null and l.process_generation > 0`, issue, project)
	if err != nil {
		return nil, err
	}
	bound := make(map[identity]struct{})
	var token claim.Token
	var gen uint64
	_, err = pgx.ForEachRow(rows, []any{&token, &gen}, func() error {
		bound[identity{token, gen}] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(unresolved, func(scope runtime.ExecutionScope) bool {
		_, hasBinding := bound[identity{scope.Claim, scope.Generation}]
		return hasBinding || scope.StartBinding != ""
	}), nil
}

// PendingTaskStopCuts lists the captured Stops that have not finished.
func PendingTaskStopCuts(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	rows, err := tx.Query(ctx, `select stop_event from task_stop_cuts
		where issue = $1 and completed_at is null order by stop_event`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// TaskStopCutPending checks for a Stop whose exact execution scopes have not ended.
func TaskStopCutPending(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var waiting bool
	err := tx.QueryRow(ctx, `select exists (select from task_stop_cuts
		where issue = $1 and completed_at is null)`, issue).Scan(&waiting)
	return waiting, err
}

// TaskStopBindingsWait checks whether a confirmed Stop still needs capture or settlement.
func TaskStopBindingsWait(ctx context.Context, tx pgx.Tx, issue string, events []int64, legacySeq int64) (bool, error) {
	var waiting bool
	err := tx.QueryRow(ctx, `select exists (
		select from unnest($2::bigint[]) selected(stop_event)
		where not exists (select from task_stop_cuts c where c.issue = $1 and c.stop_event = selected.stop_event
			and c.bindings_captured and c.completed_at is not null))
		or ($3::bigint > 0 and coalesce((select readmitted_seq <= $3 from issues where key = $1), true))`,
		issue, events, legacySeq).Scan(&waiting)
	return waiting, err
}

// TaskStopScopes returns the original unresolved scopes for one Dispatch Stop.
func TaskStopScopes(ctx context.Context, tx pgx.Tx, issue string, event int64) ([]runtime.ExecutionScope, error) {
	rows, err := tx.Query(ctx, `select `+executionScopeColumns+`
		from execution_scopes s where s.ended_at is null and exists (
			select from task_stop_cut_scopes target where target.issue = $1 and target.stop_event = $2
			and target.claim_token = s.claim_token and target.process_generation = s.generation)
		order by s.claim_token, s.generation`, issue, event)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (runtime.ExecutionScope, error) {
		return scanExecutionScope(row)
	})
}

// CompleteTaskStopCut spends only a fully captured Stop with an end receipt for every scope.
func CompleteTaskStopCut(ctx context.Context, tx pgx.Tx, issue string, event int64) (bool, error) {
	if _, err := tx.Exec(ctx, `update task_stop_cuts c set completed_at = now()
		where c.issue = $1 and c.stop_event = $2 and c.bindings_captured and c.completed_at is null
			and not exists (select from task_stop_cut_scopes target left join execution_scopes s
				on s.claim_token = target.claim_token and s.generation = target.process_generation
				where target.issue = c.issue and target.stop_event = c.stop_event and s.ended_at is null)`, issue, event); err != nil {
		return false, err
	}
	var complete bool
	err := tx.QueryRow(ctx, `select completed_at is not null from task_stop_cuts where issue = $1 and stop_event = $2`, issue, event).Scan(&complete)
	return complete, err
}
