package delivery

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type boundPullCheck struct {
	pull                     report.ResultPullRequest
	task, head, branch, base string
	importedPlan             string
}

const boundPullChecks = `
	select h.repo, h.number, h.pull_repository_id, h.pull_request_id, coalesce(bound.task_key, ''), h.head_sha, h.base_ref,
	       case when not h.base_sha_unordered and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at then coalesce(h.base_sha, '') else '' end,
	       coalesce(imported.plan_id::text, '')
	from pull_request_heads h
	left join workflow_task_pull_requests bound on (bound.repo, bound.number) = (lower(h.repo), h.number)
	left join workflow_task_imports imported on imported.issue_key = h.issue_key and bound.repo is null
	where h.issue_key = $1 and h.state = 'open' and h.attribution_complete and h.base_ref <> ''
	  and ((bound.issue_key, bound.original_repository_id, bound.original_pull_request_id) =
	       (h.issue_key, h.pull_repository_id, h.pull_request_id)
	       or (imported.plan_id is not null and h.pull_repository_id > 0 and h.pull_request_id > 0
	           and exists (select from merge_window_repositories where repo = lower(h.repo))))`

func scanBoundPullCheck(row pgx.Row) (boundPullCheck, error) {
	var c boundPullCheck
	err := row.Scan(&c.pull.Repository, &c.pull.Number, &c.pull.RepositoryID, &c.pull.PullID, &c.task, &c.head, &c.branch, &c.base, &c.importedPlan)
	return c, err
}

func (g *GateReader) returnBoundPullChecks(ctx context.Context, issue string) (held bool, err error) {
	rows, err := g.S.Deps.Store.Pool.Query(ctx, boundPullChecks+` order by h.repo, h.number`, issue)
	if err != nil {
		return false, err
	}
	checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (boundPullCheck, error) { return scanBoundPullCheck(row) })
	if err != nil || len(checks) == 0 {
		return false, err
	}
	snapshot, err := (&Server{Server: g.S}).ReadIssueWorkflow(ctx, issue)
	if err != nil {
		return false, err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return false, nil
	}
	for _, c := range checks {
		for _, slot := range w.Tasks {
			if resumed := c.resumableCheck(w, slot.Key); resumed != nil {
				moved, err := g.resumeBoundPullCheck(ctx, issue, c, w.Plan, resumed)
				if err != nil {
					return held, err
				}
				held = held || moved
				continue
			}
			attempt, from := c.selectedCheck(w, slot.Key)
			if attempt == nil {
				continue
			}
			ordinary, unknown, err := g.ordinaryBoundPullCheck(ctx, c, from)
			if err != nil {
				return held, err
			}
			held = held || unknown
			if !ordinary {
				continue
			}
			moved, err := g.staleBoundPullCheck(ctx, issue, c, w.Plan, attempt, from)
			if err != nil {
				return held, err
			}
			held = held || moved
		}
	}
	return held, nil
}

func (c boundPullCheck) selectedCheck(w *workflowstore.TaskWorkflow, key string) (*workflowstore.TaskAttempt, string) {
	pull := w.Pull(c.pull.Repository, c.pull.Number)
	if pull == nil || pull.State != "open" || pull.Head != c.head || !commitid.Valid(c.head) ||
		pull.RepositoryID != c.pull.RepositoryID || pull.PullID != c.pull.PullID {
		return nil, ""
	}
	if producer := w.MergeProducer(c.pull.Repository, c.pull.Number); producer != nil && !w.ProducerFreePullCheck(producer) {
		return nil, ""
	}
	boundTask := c.task
	if c.importedPlan != "" {
		if w.Plan.ID != c.importedPlan || !strings.EqualFold(pull.HeadRepository, pull.Repository) {
			return nil, ""
		}
		for _, task := range w.Plan.Tasks {
			if task.PullRequest != pull.Number || !strings.EqualFold(task.Repository, pull.Repository) {
				continue
			}
			if boundTask != "" {
				return nil, ""
			}
			boundTask = task.TaskKey()
		}
		if boundTask != key {
			return nil, ""
		}
	}
	attempt, from := w.BoundPullChecker(key, boundTask, pull)
	if attempt == nil || attempt.Delivered || !commitid.Valid(from) || from == c.head {
		return nil, ""
	}
	return attempt, from
}

func (g *GateReader) ordinaryBoundPullCheck(ctx context.Context, c boundPullCheck, from string) (ordinary, unknown bool, err error) {
	if g.worker == nil || !commitid.Valid(c.base) || commitid.Zero(c.base) {
		return false, true, nil
	}
	repo := c.pull.Repository
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, true, nil
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, false, err
	}
	pair := conflicts.ForwardMergePair{From: from, To: c.head}
	response, err := g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{
		Repo: repo, FetchToken: token, Base: c.base, Pairs: []conflicts.ForwardMergePair{pair},
	})
	if err != nil {
		return false, false, err
	}
	answer := response.Answers[0]
	if answer.Pair != pair || answer.Error != "" || answer.ConflictMerges == nil {
		return false, false, errors.New("the conflict worker left the bound check range unread")
	}
	if answer.BaseMergesOnly || answer.ForwardMergeOnly {
		return false, false, nil
	}
	return answer.DecidesBaseMergesOnly(), !answer.DecidesBaseMergesOnly(), nil
}

func (c boundPullCheck) resumableCheck(w *workflowstore.TaskWorkflow, key string) *workflowstore.TaskAttempt {
	pull := w.Pull(c.pull.Repository, c.pull.Number)
	if pull == nil || pull.State != "open" || pull.Head != c.head || !commitid.Valid(c.head) ||
		pull.RepositoryID != c.pull.RepositoryID || pull.PullID != c.pull.PullID {
		return nil
	}
	return w.ResumablePushStalePullCheck(key, pull)
}

func (g *GateReader) beginBoundPullCheck(ctx context.Context, issue string, c boundPullCheck) (pgx.Tx, error) {
	return g.S.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := delivery.LockPullRequestHeadWrites(ctx, tx, []report.ResultPullRequest{c.pull}); err != nil {
			return err
		}
		return store.LockOwners(ctx, tx, store.IssueOwner(issue))
	})
}

func (g *GateReader) rereadBoundPullCheck(ctx context.Context, tx pgx.Tx, issue string, c boundPullCheck,
	plan *workflowstore.Plan) (w *workflowstore.TaskWorkflow, moved bool, err error) {
	stored, err := scanBoundPullCheck(tx.QueryRow(ctx, boundPullChecks+` and h.repo = $2 and h.number = $3`, issue, c.pull.Repository, c.pull.Number))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if stored != c {
		return nil, true, nil
	}
	w, err = workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil || !w.Open || !w.Plan.TaskForm() {
		return nil, false, err
	}
	if !workflowstore.SameSelectedTaskPlan(w.Plan, plan) {
		return nil, true, nil
	}
	return w, false, nil
}

func (g *GateReader) resumeBoundPullCheck(ctx context.Context, issue string, c boundPullCheck, plan *workflowstore.Plan,
	prior *workflowstore.TaskAttempt) (moved bool, err error) {
	tx, err := g.beginBoundPullCheck(ctx, issue, c)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	w, moved, err := g.rereadBoundPullCheck(ctx, tx, issue, c, plan)
	if w == nil || err != nil {
		return moved, err
	}
	current := c.resumableCheck(w, prior.TaskKey)
	if current == nil || current.ID != prior.ID || current.Report.ID != prior.Report.ID {
		return current != nil, nil
	}
	stale := workflowstore.EncodeStalePullCheckSerial(current.CheckSerial, workflowstore.PullCheckStaleOrdinaryHead)
	tag, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'pass', check_serial = nullif($4, 0)
		where issue_key = $1 and id = $2::uuid and run_id = $3::uuid and task_decision = 'stale' and check_serial = $5`,
		issue, current.Report.ID, current.ID, current.CheckSerial, stale)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	return false, g.publishTaskCarry(ctx, tx, w, current.Task)
}

func (g *GateReader) staleBoundPullCheck(ctx context.Context, issue string, c boundPullCheck, plan *workflowstore.Plan,
	prior *workflowstore.TaskAttempt, priorHead string) (moved bool, err error) {
	tx, err := g.beginBoundPullCheck(ctx, issue, c)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	w, moved, err := g.rereadBoundPullCheck(ctx, tx, issue, c, plan)
	if w == nil || err != nil {
		return moved, err
	}
	current, from := c.selectedCheck(w, prior.TaskKey)
	if current == nil {
		return false, nil
	}
	if current.ID != prior.ID || current.Report.ID != prior.Report.ID || current.Report.Commit != prior.Report.Commit || from != priorHead {
		return true, nil
	}
	if c.importedPlan != "" {
		currentHead, err := workflowstore.ReadTaskPullHead(ctx, tx, c.pull.Repository, c.pull.Number)
		if err != nil {
			return false, err
		}
		if currentHead.Ambiguous || currentHead.Issue != issue || currentHead.Head != c.head || currentHead.Branch == "" ||
			currentHead.InRepository == nil || !*currentHead.InRepository ||
			!c.pull.MatchesIdentity(currentHead.RepositoryID, currentHead.PullRequestID) {
			return false, nil
		}
		latest, err := workflowstore.ReadTaskPullHeadByID(ctx, tx, c.pull.Repository, c.pull.Number, c.pull.RepositoryID, c.pull.PullID)
		if err != nil {
			return false, err
		}
		if latest.Ambiguous || latest.Repository != currentHead.Repository || latest.Head != currentHead.Head ||
			latest.State != "open" || latest.Issue != issue {
			return true, nil
		}
		held, _, err := delivery.RepositoryIDHeld(ctx, tx, issue, currentHead.RepositoryID)
		if err != nil || !held {
			return false, err
		}
		inserted, err := workflowstore.InsertTaskPullBinding(ctx, tx, issue, current.TaskKey, c.pull.Repository, c.pull.Number, currentHead)
		if err != nil || !inserted {
			return !inserted, err
		}
	}
	serial := workflowstore.EncodeStalePullCheckSerial(current.CheckSerial, workflowstore.PullCheckStaleOrdinaryHead)
	tag, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'stale', check_serial = $4
		where issue_key = $1 and id = $2::uuid and run_id = $3::uuid and task_decision = 'pass'`,
		issue, current.Report.ID, current.ID, serial)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	return false, g.publishTaskCarry(ctx, tx, w, current.Task)
}
