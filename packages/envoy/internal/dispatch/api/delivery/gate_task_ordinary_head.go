package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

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
// The read is against merge_window_repositories.base_sha, which a push event on the default
// branch (delivery/window_facts.go) or a reconcile (delivery/window_reconcile.go) moves, so it can
// lag the branch: a merge of a newer main then reads as not carrying. So the return is held,
// with no write, unless GitHub's head of the default branch is the recorded base. A held return
// names the repository in waits, and the caller's mark then waits for the next write of that base
// (check_states_base_waits), for a change of the base branch of an open pull request of the issue,
// or for a push to another branch that such a pull request is on, with an hourly backstop. While
// such a wait of the issue holds, the return makes no read of GitHub for that repository's pull
// requests on the default branch. For one whose head no carry names, it names the repository in
// waits again, so that the mark the caller leaves from this settle waits with it, as main's backoff
// starts again at each settle with a due mark.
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
// from. retry is true when a stored row moved between the reads and the lock, and the caller then
// leaves a retry mark. waits holds each repository whose head of the default branch GitHub
// answered other than the recorded base, and each whose wait holds the return's read back
// (waiting), with the branch, the base and the version of its row (xmin) that were read, and the
// issue's count of moves (check_states_issue_moves) read with the pull requests, before any read
// of GitHub.
func (g *GateReader) returnUncarriedTaskHeads(ctx context.Context, issue string) (retry bool, waits []checkStateBaseWait, err error) {
	ctx = g.S.Deps.WorkflowContext(ctx)
	type candidate struct {
		repo, window, head, base, branch, version string
		number                                    int
		waiting                                   bool
		moves                                     int64
	}
	rows, err := g.S.Deps.Store.Pool.Query(ctx, `
		select h.repo, b.repo, h.head_sha, case when b.default_branch = h.base_ref then b.base_sha else '' end, h.base_ref, b.xmin::text, h.number,
		       b.default_branch = h.base_ref and exists (select from check_states_base_waits w join check_states_owed o on o.id = w.mark
		               where w.repo = b.repo and o.issue_key = h.issue_key and w.held_until > now()),
		       coalesce((select m.moves from check_states_issue_moves m where m.issue_key = h.issue_key), 0)
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo)
		where h.issue_key = $1 and h.state = 'open' and h.attribution_complete and h.base_ref <> ''
		order by h.repo, h.number`, issue)
	if err != nil {
		return false, nil, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.window, &c.head, &c.base, &c.branch, &c.version, &c.number, &c.waiting, &c.moves)
		return c, err
	})
	if err != nil || len(candidates) == 0 {
		return false, nil, err
	}
	snapshot, err := (&Server{Server: g.S}).ReadIssueWorkflow(ctx, issue)
	if err != nil {
		return false, nil, err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return false, nil, nil
	}
	for _, c := range candidates {
		producer := uncarriedTaskProducer(w, c.repo, c.number, c.head)
		if producer == nil {
			continue
		}
		ordinary, unknown, err := g.ordinaryTaskHead(ctx, issue, c.repo, c.base, c.branch, producer.Report.Commit, c.head, c.waiting)
		if err != nil {
			return retry, waits, err
		}
		if unknown {
			waits = addBaseWait(waits, checkStateBaseWait{repo: c.window, branch: c.branch, base: c.base, version: c.version, moves: c.moves, waiting: c.waiting})
		}
		if !ordinary {
			continue
		}
		moved, err := g.returnTaskHead(ctx, issue, c.repo, c.number, c.head, c.base, c.branch, producer)
		if err != nil {
			return retry, waits, err
		}
		retry = retry || moved
	}
	return retry, waits, nil
}

type checkStateBaseWait struct {
	repo, branch, base, version string
	moves                       int64
	waiting                     bool
}

func addBaseWait(waits []checkStateBaseWait, wait checkStateBaseWait) []checkStateBaseWait {
	if slices.ContainsFunc(waits, func(held checkStateBaseWait) bool { return held.repo == wait.repo }) {
		return waits
	}
	return append(waits, wait)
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
// branch is not the recorded base, and when waiting holds the read of that head back.
func (g *GateReader) ordinaryTaskHead(ctx context.Context, issue, repo, base, branch, from, head string, waiting bool) (ordinary, unknown bool, err error) {
	var carried bool
	if err := g.S.Deps.Store.Pool.QueryRow(ctx, `select exists (select from workflow_task_carried_heads
		where issue_key = $1 and head_sha = $2)`, issue, head).Scan(&carried); err != nil || carried {
		return false, false, err
	}
	if waiting {
		return false, true, nil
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
	_, _ = g.S.Deps.GitHub.Branch(ctx, token, owner, name, branch)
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
	var carried bool
	err = tx.QueryRow(ctx, `
		select h.head_sha, h.base_ref, case when b.default_branch = h.base_ref then b.base_sha else '' end,
			exists (select from workflow_task_carried_heads c where c.issue_key = h.issue_key and c.head_sha = h.head_sha)
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo)
		where h.repo = $1 and h.number = $2 and h.issue_key = $3 and h.state = 'open' and h.attribution_complete`,
		repo, number, issue).Scan(&stored, &storedBranch, &storedBase, &carried)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stored != head || storedBranch != branch || storedBase != base || carried {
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
