package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// IssueClose is one workflow close of an issue, as its issue_suspend outbox row names it: the run
// it closed (the issue's generation and its tree root's) and the row, written after the close's
// per-role stops. A later start supersedes it even within the same generation. TurnStart is the
// turn start a left pod's close fences on (record.IssueSuspend.TurnStart), nil for every other
// close.
type IssueClose struct {
	Issue, Tree                     string
	IssueGeneration, TreeGeneration uint64
	Row                             int64
	TurnStart                       *time.Time
}

// IssueSuspension decides whether a workflow close may suspend its issue's Sandbox now, in one
// short transaction under the shared serializer: false, finishing the close without acting, once
// the run it closed is over (the root no longer lingers at its generation, the issue is no child
// that left the workflow done, and no pause it has not come back from holds it with its work saved:
// a move to backlog, or the legion label taken off a root, record.Issue.ReturnsFromBacklog), a
// start that will start the issue was written, or the tree's cleanup is reserved, which deletes
// the Sandbox this close would; a wait while one of the close's
// role stops (a suspend, an issue close, or a role stop of an idle release) is unfinished or a
// stored claim of the issue may still hold a process. The close deletes the issue's Sandbox once
// its pod is gone, which costs a claim of the issue nothing it still holds: the role Secrets go
// with it and the issue's next launch writes its own, and no session lives there — an issue pod's
// disk goes with the pod. The caller holds the runtime's launch turn of the issue's pod through
// this check and its Sandbox patch, never this transaction. outOfWorkflow is the workflow's rule
// for a status that takes an issue out of it (record.OutOfWorkflow), which the store does not
// restate.
//
// A start that will start the issue is one a claim has already run (claims.last_start_row), a
// queued look of a production check, or a queued start of the retro Legion runs after a close:
// the retro's own (retroRun) and the root architect's wake for the finding that retro publishes
// (retroWake). Every other queued start row is one the outbox's own start fence or its
// lingering-tree guard will decline, so finishing the suspension on such a row would release
// nothing and leave the Sandbox, the pod and the disk under it standing with no row left to try.
// The look and the retro's two are the queued starts kept, because they are the ones an issue out
// of the workflow still runs: a merged root's close queues the suspensions and then the first
// look's start in the same transaction, so that start stands above them, and a suspension that
// acted there would delete the Sandbox and the pod immediately before the look resumed its role in
// them; a retro's start resumes or launches its agent in the same pod, and the retro's own end
// queues the next suspension (INFRA-5602).
//
// A left pod's close that fences on a turn start (IssueClose.TurnStart) finishes without acting
// too where a claim of the issue started a turn after it (claims.last_turn_start, compared on the
// database's own precision): the stop of that claim's role held for the same turn, and that turn
// may have made work the close's read did not see. The claim may stop later by another route, an
// operator's stop or its relaunches running out, and a suspension still waiting would then
// delete the disk with no read; finished now, nothing of the close outlives the hold, and the next
// idle pass decides the close again (workflow.LeftPodClose).
func (s *Store) IssueSuspension(ctx context.Context, project string, close IssueClose, outOfWorkflow func(status string) bool) (bool, error) {
	if close.Issue == "" || close.Tree == "" || close.IssueGeneration == 0 || close.TreeGeneration == 0 || close.Row <= 0 {
		return false, errors.New("issue suspension requires issue, tree, both generations and its outbox row")
	}
	var act bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		var issueGeneration, rootGeneration int64
		var issuePhase, status string
		var lingering, saved, labelOff bool
		err := tx.QueryRow(ctx, `select i.generation, i.phase, i.status, root.tree_generation, root.linger_until is not null,
				i.backlog_saved_at is not null, i.key = i.tree and not i.handed_over
			from issues i join issues root on root.key = i.tree where i.key = $1 and i.tree = $2`,
			close.Issue, close.Tree).Scan(&issueGeneration, &issuePhase, &status, &rootGeneration, &lingering, &saved, &labelOff)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leftDone := close.Issue != close.Tree && phase.Phase(issuePhase) == phase.Done && outOfWorkflow(status)
		paused := saved && (outOfWorkflow(status) || labelOff)
		if saved && !paused {
			if paused, err = ancestorHolds(ctx, tx, close.Issue, outOfWorkflow); err != nil {
				return err
			}
		}
		if uint64(issueGeneration) != close.IssueGeneration || uint64(rootGeneration) != close.TreeGeneration || !(lingering || leftDone || paused) {
			return nil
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

// ancestorHolds is whether an issue of issue's parent chain holds it (record.Issue.HoldsBelow): a
// pause of that issue stands that comes back by nothing of its own, its save still to succeed, its
// status out of the workflow (outOfWorkflow, the workflow's rule), its phase done, or a root whose
// legion label is off. The issue's own pause then holds it too, whatever its own status.
func ancestorHolds(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (bool, error) {
	rows, err := tx.Query(ctx, `with recursive up(key) as (select parent from issues where key = $1
		union select p.parent from issues p join up on p.key = up.key)
		select a.status, a.phase, a.backlog_saved_at is not null, a.key = a.tree and not a.handed_over
		from up join issues a on a.key = up.key where a.backlog_paused_at is not null`, issue)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	holds := false
	for rows.Next() {
		var status, at string
		var saved, labelOff bool
		if err := rows.Scan(&status, &at, &saved, &labelOff); err != nil {
			return false, err
		}
		holds = holds || !(saved && !outOfWorkflow(status) && phase.Phase(at) != phase.Done && !labelOff)
	}
	return holds, rows.Err()
}

// IssueStopsLanded is whether every role stop of close's issue has landed and no stored claim of
// it may still hold a process (issueStopFences), read without deciding the close: what a paused
// issue's close needs before the pod's launcher reads its workspace a last time, since an agent
// that still runs may still write. A reserved cleanup answers false with no error; a stop that has
// not landed is a wait error, as it is to the close itself.
func (s *Store) IssueStopsLanded(ctx context.Context, project string, close IssueClose) (bool, error) {
	var landed bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		landed, err = issueStopFences(ctx, tx, project, close.Issue, close.Tree, "suspension", close.Row, close.IssueGeneration)
		return err
	})
	return landed, err
}

// issueStopFences are three checks a close's authorizer and a release's both make (a close's
// last), in the order both make them and against the caller's own transaction: the tree's cleanup
// reservation, the issue's own unfinished role stops, and a stored claim of the issue that may
// still hold a process. what is the noun the caller's waits are read with ("suspension",
// "release").
//
// It answers false with no error for a reserved cleanup, which deletes the Sandbox the caller
// would and so finishes the caller without acting, and a wait error for each of the other two,
// which the caller is retried on. Both read the same `suspend`, `step_stop` and `issue_close` ops,
// so each waits on the issue's role stops, and on the stop of a stopped task's step (workflow's
// stopTask).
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
		and payload->>'op' in ('suspend', 'step_stop', 'issue_close') and (payload->>'generation')::bigint = $3)`,
		issue, row, generation).Scan(&stopping); err != nil {
		return false, err
	}
	if stopping {
		return false, wait.Errorf("issue %s %s waits for its role stop effects", issue, what)
	}
	var pending string
	err := tx.QueryRow(ctx, `select token || ':' || state from claims where project = $1 and issue = $2 and `+claimMayRun+`
		order by token limit 1`, project, issue).Scan(&pending)
	if err == nil {
		return false, wait.Errorf("issue %s %s waits for stored claim %s", issue, what, pending)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return true, nil
}
