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
}

const boundPullChecks = `
	select h.repo, h.number, h.pull_repository_id, h.pull_request_id, bound.task_key, h.head_sha, h.base_ref,
	       case when not h.base_sha_unordered and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at then coalesce(h.base_sha, '') else '' end
	from workflow_task_pull_requests bound
	join pull_request_heads h on (bound.repo, bound.number, bound.issue_key) = (lower(h.repo), h.number, h.issue_key)
	  and (bound.original_repository_id, bound.original_pull_request_id) = (h.pull_repository_id, h.pull_request_id)
	where bound.issue_key = $1 and h.state = 'open' and h.attribution_complete and h.base_ref <> ''`

func scanBoundPullCheck(row pgx.Row) (boundPullCheck, error) {
	var c boundPullCheck
	err := row.Scan(&c.pull.Repository, &c.pull.Number, &c.pull.RepositoryID, &c.pull.PullID, &c.task, &c.head, &c.branch, &c.base)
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
	attempt, from := w.BoundPullChecker(key, c.task, pull)
	if attempt == nil || !attempt.PassStands || attempt.Delivered || attempt.Report == nil ||
		attempt.Decision != report.TaskPass || !commitid.Valid(from) || from == c.head {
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

func (g *GateReader) staleBoundPullCheck(ctx context.Context, issue string, c boundPullCheck, plan *workflowstore.Plan,
	prior *workflowstore.TaskAttempt, priorHead string) (moved bool, err error) {
	tx, err := g.S.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := delivery.LockPullRequestHeadWrites(ctx, tx, []report.ResultPullRequest{c.pull}); err != nil {
			return err
		}
		return store.LockOwners(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	stored, err := scanBoundPullCheck(tx.QueryRow(ctx, boundPullChecks+` and h.repo = $2 and h.number = $3`, issue, c.pull.Repository, c.pull.Number))
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stored != c {
		return true, nil
	}
	w, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if !w.Open || !w.Plan.TaskForm() {
		return false, nil
	}
	if !workflowstore.SameSelectedTaskPlan(w.Plan, plan) {
		return true, nil
	}
	current, from := c.selectedCheck(w, prior.TaskKey)
	if current == nil {
		return false, nil
	}
	if current.ID != prior.ID || current.Report.ID != prior.Report.ID || current.Report.Commit != prior.Report.Commit || from != priorHead {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'stale'
		where issue_key = $1 and id = $2::uuid and task_decision = 'pass'`, issue, current.Report.ID)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	return false, g.publishTaskCarry(ctx, tx, w, current.Task)
}
