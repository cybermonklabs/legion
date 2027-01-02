package delivery

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ordinaryHeadBase answers the recorded base of h where h goes to the default branch, and "" where
// it goes to another base. Its second column is true where h goes to the default branch and
// Dispatch does not know that branch's head.
var ordinaryHeadBase = `case when b.default_branch = h.base_ref then coalesce(` + store.RecordedDefaultBranchTip + `, '') else '' end,
			coalesce(b.default_branch = h.base_ref, true) and ` + store.RecordedDefaultBranchTip + ` is null`

// returnUncarriedTaskHeads sends a task-form delivery back to its producer when the head of its
// open pull request moved by an ordinary commit after the producer's pass (R27: an ordinary new
// commit needs new passes). Without it, the producer's pass stands on its decision alone
// (workflowstore inputStillStands), so every check that attests it still stands, no slot is
// ready, and the gate holds the merge for ever on task_delivery_head.
//
// A head is ordinary when no carry names it and the conflict worker's forward-merge read, the one
// the merger and the gate use (acceptanceCarries: BaseMergesOnly or ForwardMergeOnly), answers
// that the producer's reported commit does not carry to it. So a merge of the base, with or
// without a conflict, carries the passes; an own commit, a rebase, a force-push, an own commit
// followed by a merge of the base, and a merge of another task's head do not (v-conflict-merge:
// "In case 4 Dispatch marks the tester's, reviewer's and owner's passes stale."). Git's merge of
// the parents is not compared. A change of the base branch, a dismissed review or a request for changes moves no
// head and is not read here. GitHub reviews are never read: an approval of the new head passes no
// step.
//
// The read is against the newest commit of the default branch that Dispatch knows, which a push
// event or a read of GitHub moves, so it can lag the branch: a merge of a newer main then reads as
// not carrying. So the return is held, with no write, unless GitHub's head of the default branch is
// that commit; its move owes the issue again (repository_base_changed), and the next settle decides.
//
// A pull request on another base, whose base_ref is not the default branch, uses that base's own
// classification: Dispatch records no tip for that branch, so the read is against GitHub's head of
// it (ordinaryTaskHead). A merge of that base carries the passes; a merge of the default branch
// into it is an ordinary commit. A failed read of the branch leaves the decision open and writes
// nothing, as it does for the default branch.
//
// The return marks the producer's report stale under the issue lock and moves readiness, so the
// producer's task runs again and reports the new head; the checks that attest it, and the
// acceptance that needs them, then run again on its new report. The gate lists their missing
// current passes until they do.
//
// Every GitHub and conflict-worker read (ordinaryTaskHead) is made before the issue lock is taken.
// Under the lock (returnTaskHead) only stored rows are compared with what those reads were made
// from. held is true when a decision is left open: Dispatch does not know the default branch's head,
// GitHub's branch head is not the recorded base, or a stored row moved between the reads and the
// lock. A base move owes the issue only when it has a stored task input (repository_base_changed),
// so the caller leaves a retry mark for a held decision.
func (g *GateReader) returnUncarriedTaskHeads(ctx context.Context, issue string) (held bool, err error) {
	ctx = g.S.Deps.WorkflowContext(ctx)
	type candidate struct {
		repo, head, base, branch string
		number                   int
		unknown                  bool
	}
	rows, err := g.S.Deps.Store.Pool.Query(ctx, `
		select h.repo, h.head_sha, `+ordinaryHeadBase+`, h.base_ref, h.number
		from pull_request_heads h
		join merge_window_repositories w on w.repo = lower(h.repo)
		`+store.PullRequestDefaultBranchJoins+`
		where h.issue_key = $1 and h.state = 'open' and h.attribution_complete and h.base_ref <> ''
		order by h.repo, h.number`, issue)
	if err != nil {
		return false, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.head, &c.base, &c.unknown, &c.branch, &c.number)
		return c, err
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
		producer := uncarriedTaskProducer(w, c.repo, c.number, c.head)
		if producer == nil {
			continue
		}
		if c.unknown {
			held = true
			continue
		}
		ordinary, unknown, err := g.ordinaryTaskHead(ctx, issue, c.repo, c.base, c.branch, producer.Report.Commit, c.head)
		if err != nil {
			return held, err
		}
		held = held || unknown
		if !ordinary {
			continue
		}
		moved, err := g.returnTaskHead(ctx, issue, c.repo, c.number, c.head, c.base, c.branch, producer)
		if err != nil {
			return held, err
		}
		held = held || moved
	}
	return held, nil
}

// uncarriedTaskProducer returns the attempt whose standing pass delivers the open pull request at
// a commit other than head, or nil.
func uncarriedTaskProducer(w *workflowstore.TaskWorkflow, repo string, number int, head string) *workflowstore.TaskAttempt {
	pull := w.Pull(repo, number)
	if pull == nil || pull.State != "open" || pull.Head != head || !commitid.Valid(head) {
		return nil
	}
	producer := w.MergeProducer(repo, number)
	if producer == nil || !producer.PassStands || producer.Delivered || producer.Report == nil ||
		producer.Decision != "pass" || !commitid.Valid(producer.Report.Commit) || producer.Report.Commit == head {
		return nil
	}
	return producer
}

// ordinaryTaskHead answers, from reads made with no lock held, whether head is ordinary: no carry
// names it, and the conflict worker answers that from does not carry to it across merges of the
// base. base is the recorded base when branch is the default branch, and "" when branch is another
// base, which then is GitHub's head of branch. unknown is true when GitHub's head of the default
// branch is not the recorded base.
func (g *GateReader) ordinaryTaskHead(ctx context.Context, issue, repo, base, branch, from, head string) (ordinary, unknown bool, err error) {
	var carried bool
	if err := g.S.Deps.Store.Pool.QueryRow(ctx, `select exists (select from workflow_task_carried_heads
		where issue_key = $1 and head_sha = $2)`, issue, head).Scan(&carried); err != nil || carried {
		return false, false, err
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, false, nil
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, false, err
	}
	tip, err := g.S.Deps.GitHub.Branch(ctx, token, owner, name, branch)
	if err != nil {
		return false, false, err
	}
	if base == "" {
		base = tip
	} else if tip != base {
		return false, true, nil
	}
	carries, err := g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: from, To: head}})
	return err == nil && !carries, false, err
}

// returnTaskHead writes the return under the issue lock. It makes no GitHub or conflict-worker
// read. It compares only stored rows with what the reads of ordinaryTaskHead were made from: the
// workflow and the producer's report, the open head and its base branch, the recorded base when
// that branch is the default branch, and the carries of the head. moved is true when one of those
// rows changed since the reads; it then writes nothing.
func (g *GateReader) returnTaskHead(ctx context.Context, issue, repo string, number int, head, base, branch string, producer *workflowstore.TaskAttempt) (moved bool, err error) {
	tx, err := g.S.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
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
	current := uncarriedTaskProducer(held, repo, number, head)
	if current == nil || current.ID != producer.ID || current.Report.ID != producer.Report.ID {
		return false, nil
	}
	var stored, storedBranch, storedBase string
	var unknown, carried bool
	err = tx.QueryRow(ctx, `
		select h.head_sha, h.base_ref, `+ordinaryHeadBase+`,
			exists (select from workflow_task_carried_heads c where c.issue_key = h.issue_key and c.head_sha = h.head_sha)
		from pull_request_heads h
		join merge_window_repositories w on w.repo = lower(h.repo)
		`+store.PullRequestDefaultBranchJoins+`
		where h.repo = $1 and h.number = $2 and h.issue_key = $3 and h.state = 'open' and h.attribution_complete`,
		repo, number, issue).Scan(&stored, &storedBranch, &storedBase, &unknown, &carried)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if unknown || stored != head || storedBranch != branch || storedBase != base || carried {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `update workflow_run_reports set task_decision = 'stale'
		where id = $1::uuid and task_decision = 'pass'`, current.Report.ID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	return false, g.publishTaskCarry(ctx, tx, held, current.Task)
}
