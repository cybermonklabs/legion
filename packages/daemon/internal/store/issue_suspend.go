package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type IssueClose struct {
	Issue, Tree                     string
	IssueGeneration, TreeGeneration uint64
	Row                             int64
	TurnStart                       *time.Time
}

func (s *Store) IssueSuspension(ctx context.Context, project string, close IssueClose, outOfWorkflow func(status string) bool) (bool, error) {
	if close.Issue == "" || close.Tree == "" || close.IssueGeneration == 0 || close.TreeGeneration == 0 || close.Row <= 0 {
		return false, errors.New("issue suspension requires issue, tree, both generations and its outbox row")
	}
	var act bool
	err := ReadScoped(ctx, s.pool, "issue suspend", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var issueGeneration, rootGeneration int64
		var issuePhase, status string
		var lingering bool
		err := tx.QueryRow(ctx, `select i.generation, i.phase, i.status, root.tree_generation, root.linger_until is not null
			from issues i join issues root on root.key = i.tree where i.key = $1 and i.tree = $2`,
			close.Issue, close.Tree).Scan(&issueGeneration, &issuePhase, &status, &rootGeneration, &lingering)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leftDone := close.Issue != close.Tree && phase.Phase(issuePhase) == phase.Done && outOfWorkflow(status)
		if uint64(issueGeneration) != close.IssueGeneration || uint64(rootGeneration) != close.TreeGeneration || !(lingering || leftDone) {
			return nil
		}
		if close.Issue != close.Tree && !outOfWorkflow(status) {
			// The hand-over of a child its root's close left unfinished moves the child to its own tree, where its work
			// goes on in this Sandbox. A suspension of the old tree no longer applies to it once that hand-over is
			// written; the child's own close, after it left the workflow, still deletes the Sandbox.
			var handedOver bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from handovers
				where issue = $1 and tree = $2 and not cancelled)`, close.Issue, close.Tree).Scan(&handedOver); err != nil {
				return err
			}
			if handedOver {
				return nil
			}
		}
		var restarted bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from claims where project = $1 and issue = $2 and last_start_row > $3)
			or exists (select 1 from outbox where issue = $2 and id > $3 and kind = 'supervise'
			and payload->>'op' = 'start' and (coalesce((payload->>'checkLook')::bigint, 0) > 0
				or coalesce((payload->>'retroRun')::bigint, 0) > 0 or coalesce((payload->>'retroWake')::boolean, false)))`,
			project, close.Issue, close.Row).Scan(&restarted); err != nil {
			return err
		}
		if restarted {
			return nil
		}
		if close.TurnStart != nil {
			var turned bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from claims where project = $1 and issue = $2 and last_turn_start > $3)`,
				project, close.Issue, *close.TurnStart).Scan(&turned); err != nil {
				return err
			}
			if turned {
				return nil
			}
		}
		may, err := issueStopFences(ctx, tx, project, close.Issue, close.Tree, "suspension", close.Row, close.IssueGeneration)
		if err != nil {
			return err
		}
		act = may
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("authorize issue suspension: %w", err)
	}
	return act, nil
}

func issueStopFences(ctx context.Context, tx pgx.Tx, project, issue, tree, what string, row int64, generation uint64) (bool, error) {
	var reserved bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from tree_lifecycles
		where project = $1 and tree = $2 and cleanup_started)`, project, tree).Scan(&reserved); err != nil {
		return false, err
	}
	if reserved {
		return false, nil
	}
	var stopping bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox where issue = $1 and id < $2 and kind = 'supervise'
		and payload->>'op' in ('end_session', 'step_stop', 'issue_close') and (payload->>'generation')::bigint = $3)`,
		issue, row, generation).Scan(&stopping); err != nil {
		return false, err
	}
	if stopping {
		return false, wait.Errorf("issue %s %s waits for its role stop effects", issue, what)
	}
	var pending, reason string
	err := tx.QueryRow(ctx, `select token || ':' || state, case
		when state in ('shim_connected', 'registered', 'ready', 'working', 'idle')
			and nullif(locator->>'incarnation', '') is not null and process_ended_at is null and uncertain_streak = 0
		then 'process recorded as running' else 'process liveness unknown' end
		from claims where project = $1 and issue = $2 and `+claimMayRun+`
		order by token limit 1`, project, issue).Scan(&pending, &reason)
	if err == nil {
		return false, wait.Errorf("issue %s %s waits for stored claim %s, %s", issue, what, pending, reason)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return true, nil
}
