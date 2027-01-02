package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type ordinaryHeadCandidate struct {
	repo, head, base, observedBase, branch, boundTask string
	repositoryID, pullID                              int64
	window                                            bool
}

const ordinaryHeadCandidates = `
	select h.repo, h.head_sha, case when b.default_branch = h.base_ref then b.base_sha else '' end,
	       case when not h.base_sha_unordered and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at then coalesce(h.base_sha, '') else '' end,
	       h.base_ref, h.number, coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       coalesce(bound.task_key, ''), b.repo is not null
	from pull_request_heads h
	left join merge_window_repositories b on b.repo = lower(h.repo)
	left join workflow_task_pull_requests bound on (bound.repo, bound.number, bound.issue_key) = (lower(h.repo), h.number, h.issue_key)
	  and (bound.original_repository_id, bound.original_pull_request_id) = (h.pull_repository_id, h.pull_request_id)
	where h.issue_key = $1 and h.state = 'open' and h.attribution_complete and h.base_ref <> ''
	  and (b.repo is not null or bound.task_key is not null)`

func scanOrdinaryHeadCandidate(row pgx.Row) (ordinaryHeadCandidate, error) {
	var c ordinaryHeadCandidate
	err := row.Scan(&c.repo, &c.head, &c.base, &c.observedBase, &c.branch, &c.number, &c.repositoryID, &c.pullID, &c.boundTask, &c.window)
	return c, err
}

func (c ordinaryHeadCandidate) carried(ctx context.Context, q store.Queryer, issue, receipt, base string) (bool, error) {
	var holds bool
	err := q.QueryRow(ctx, `select exists (select from workflow_task_carried_heads
		where issue_key = $1 and head_sha = $2 and ($3 = '' or
		  (receipt_id::text = $3 and repository = lower($4) and pull_request = $5 and base_ref = $6 and base_sha = $7 and not joined_withdrawn)))`,
		issue, c.head, receipt, c.repo, c.number, c.branch, base).Scan(&holds)
	return holds, err
}

func (g *GateReader) returnUncarriedTaskHeads(ctx context.Context, issue string) (held bool, err error) {
	ctx = g.S.Deps.WorkflowContext(ctx)
	rows, err := g.S.Deps.Store.Pool.Query(ctx, ordinaryHeadCandidates+` order by h.repo, h.number`, issue)
	if err != nil {
		return false, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ordinaryHeadCandidate, error) {
		return scanOrdinaryHeadCandidate(row)
	})
	if err != nil || len(candidates) == 0 {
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
	for _, c := range candidates {
		attempt, checker := c.result(w)
		if attempt == nil {
			continue
		}
		ordinary, unknown, base, err := g.ordinaryTaskHead(ctx, issue, c, attempt, checker)
		if err != nil {
			return held, err
		}
		held = held || unknown
		if !ordinary {
			continue
		}
		moved, err := g.returnTaskHead(ctx, issue, c, w.Plan, attempt, checker, base)
		if err != nil {
			return held, err
		}
		held = held || moved
	}
	return held, nil
}

func (c ordinaryHeadCandidate) result(w *workflowstore.TaskWorkflow) (*workflowstore.TaskAttempt, bool) {
	pull := w.Pull(c.repo, c.number)
	if pull == nil || pull.State != "open" || pull.Head != c.head || !commitid.Valid(c.head) {
		return nil, false
	}
	attempt := w.MergeProducer(c.repo, c.number)
	checker := attempt == nil || w.ProducerFreePullCheck(attempt)
	if checker {
		if c.boundTask == "" || pull.RepositoryID != c.repositoryID || pull.PullID != c.pullID {
			return nil, false
		}
		attempt = w.BoundPullChecker(c.boundTask, pull)
	} else if !c.window {
		return nil, false
	}
	if attempt == nil || !attempt.PassStands || attempt.Delivered || attempt.Report == nil ||
		attempt.Decision != report.TaskPass || !commitid.Valid(attempt.Report.Commit) || attempt.Report.Commit == c.head {
		return nil, false
	}
	return attempt, checker
}

func (g *GateReader) ordinaryTaskHead(ctx context.Context, issue string, c ordinaryHeadCandidate, attempt *workflowstore.TaskAttempt, checker bool) (ordinary, unknown bool, base string, err error) {
	if !checker {
		if carried, err := c.carried(ctx, g.S.Deps.Store.Pool, issue, "", ""); err != nil || carried {
			return false, false, "", err
		}
	}
	if checker && (!commitid.Valid(c.observedBase) || commitid.Zero(c.observedBase)) {
		return false, true, "", nil
	}
	owner, name, ok := strings.Cut(c.repo, "/")
	if !ok {
		return false, false, "", nil
	}
	token, err := g.contentsToken(ctx, owner, name, c.repo)
	if err != nil {
		return false, false, "", err
	}
	tip := c.observedBase
	if !checker {
		tip, err = g.S.Deps.GitHub.Branch(ctx, token, owner, name, c.branch)
		if err != nil {
			return false, false, "", err
		}
		if c.base != "" && tip != c.base {
			return false, true, "", nil
		}
	}
	pair := conflicts.ForwardMergePair{From: attempt.Report.Commit, To: c.head}
	if !checker {
		carries, err := g.acceptanceCarries(ctx, issue, c.repo, tip, []conflicts.ForwardMergePair{pair})
		return err == nil && !carries, false, tip, err
	}
	if carried, err := c.carried(ctx, g.S.Deps.Store.Pool, issue, attempt.Report.ID, tip); err != nil || carried {
		return false, false, tip, err
	}
	if g.worker == nil {
		return false, true, tip, nil
	}
	response, err := g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{
		Repo: c.repo, FetchToken: token, Base: tip, Pairs: []conflicts.ForwardMergePair{pair},
	})
	if err != nil {
		return false, false, tip, err
	}
	answer := response.Answers[0]
	if answer.Pair != pair || answer.Error != "" || answer.ConflictMerges == nil {
		return false, false, tip, fmt.Errorf("read ordinary head of %s: the worker left the check range unread", issue)
	}
	if answer.BaseMergesOnly || answer.ForwardMergeOnly {
		return false, false, tip, nil
	}
	return answer.DecidesBaseMergesOnly(), !answer.DecidesBaseMergesOnly(), tip, nil
}

func (g *GateReader) returnTaskHead(ctx context.Context, issue string, c ordinaryHeadCandidate, plan *workflowstore.Plan,
	prior *workflowstore.TaskAttempt, checker bool, base string) (moved bool, err error) {
	tx, err := g.S.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if checker {
		if err := delivery.LockPullRequestHeadWrites(ctx, tx, []report.ResultPullRequest{{
			Repository: c.repo, Number: c.number, RepositoryID: c.repositoryID, PullID: c.pullID,
		}}); err != nil {
			return false, err
		}
	}
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return false, err
	}
	held, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if !held.Open || !held.Plan.TaskForm() {
		return false, nil
	}
	stored, err := scanOrdinaryHeadCandidate(tx.QueryRow(ctx, ordinaryHeadCandidates+` and h.repo = $2 and h.number = $3`, issue, c.repo, c.number))
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stored != c || checker && !workflowstore.SameSelectedTaskPlan(held.Plan, plan) {
		return true, nil
	}
	current, check := stored.result(held)
	if current == nil {
		return false, nil
	}
	if check != checker || current.ID != prior.ID || current.Report.ID != prior.Report.ID || current.Report.Commit != prior.Report.Commit {
		return true, nil
	}
	receipt := ""
	if checker {
		receipt = current.Report.ID
	}
	carried, err := stored.carried(ctx, tx, issue, receipt, base)
	if err != nil || carried {
		return carried, err
	}
	tag, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'stale'
		where issue_key = $1 and id = $2::uuid and task_decision = 'pass'`, issue, current.Report.ID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	return false, g.publishTaskCarry(ctx, tx, held, held.Slot(current.TaskKey).ID)
}
