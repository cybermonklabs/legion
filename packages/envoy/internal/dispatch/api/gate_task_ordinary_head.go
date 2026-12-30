package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
// lag the branch: a merge of a newer main then reads as not carrying. Dispatch holds the decision
// until the recorded base moves or a later queue read confirms it again.
//
// The return marks the producer's report stale under the issue lock and moves readiness, so the
// producer's task runs again and reports the new head; the checks that attest it, and the
// acceptance that needs them, then run again on its new report. The gate lists their missing
// current passes until they do.
//
// Every GitHub and conflict-worker read (ordinaryTaskHead) is made before the issue lock is taken.
// Under the lock (returnTaskHead) only stored rows are compared with what those reads were made
// from. If it finds a moved row, the settler retries. If the GitHub tip disagrees with the
// recorded base, the window's next observation wakes the issue. Repositories outside an active
// window still need a retry because they have no writer of the base to wake them.
func (g *GateReader) returnUncarriedTaskHeads(ctx context.Context, issue string) (retry bool, err error) {
	type candidate struct {
		repo, head, base, branch string
		number                   int
	}
	rows, err := g.s.Deps.Store.Pool.Query(ctx, `
		select h.repo, h.head_sha, b.base_sha, b.default_branch, h.number
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo) and b.default_branch = h.base_ref
		where h.issue_key = $1 and h.state = 'open' and h.attribution_complete
		order by h.repo, h.number`, issue)
	if err != nil {
		return false, err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.head, &c.base, &c.branch, &c.number)
		return c, err
	})
	if err != nil {
		return false, err
	}
	if len(candidates) == 0 {
		return false, g.recordTaskBaseWaits(ctx, issue, nil, nil, nil)
	}
	snapshot, err := g.s.readIssueWorkflow(ctx, issue)
	if err != nil {
		return false, err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return false, g.recordTaskBaseWaits(ctx, issue, nil, nil, nil)
	}
	var repos, branches, bases []string
	for _, c := range candidates {
		producer := uncarriedTaskProducer(w, c.repo, c.number, c.head)
		if producer == nil {
			continue
		}
		ordinary, unknown, err := g.ordinaryTaskHead(ctx, issue, c.repo, c.base, c.branch, producer.Report.Commit, c.head)
		if err != nil {
			return retry, err
		}
		if unknown {
			if slices.ContainsFunc(g.s.Deps.MergeWindowRepos, func(repo string) bool { return strings.EqualFold(repo, c.repo) }) {
				repos = append(repos, strings.ToLower(c.repo))
				branches = append(branches, c.branch)
				bases = append(bases, c.base)
			} else {
				retry = true
			}
		}
		if !ordinary {
			continue
		}
		moved, err := g.returnTaskHead(ctx, issue, c.repo, c.number, c.head, c.base, producer)
		if err != nil {
			return retry, err
		}
		retry = retry || moved
	}
	return retry, g.recordTaskBaseWaits(ctx, issue, repos, branches, bases)
}

func (g *GateReader) recordTaskBaseWaits(ctx context.Context, issue string, repos, branches, bases []string) error {
	_, err := duty.ExecFenced(ctx, g.s.Deps.Store.Pool, `
		with expected as materialized (
			select distinct repo, branch, base from unnest($2::text[], $3::text[], $4::text[]) e(repo, branch, base)
		), locked as materialized (
			select b.repo, b.default_branch, b.base_sha
			from merge_window_repositories b join (select distinct repo from expected) e using (repo)
			order by b.repo for share of b
		), waiting as materialized (
			select e.repo from expected e join locked b
				on (b.repo, b.default_branch, b.base_sha) = (e.repo, e.branch, e.base)
		), cleared as (
			delete from check_state_base_waits h where h.issue_key = $1
				and not exists (select from waiting w where w.repo = h.repo)
		), parked as (
			insert into check_state_base_waits (issue_key, repo)
			select $1, repo from waiting on conflict (issue_key, repo) do nothing
		), owe as (
			insert into check_states_owed (issue_key) select $1
			where false and exists (select from expected e where not exists (select from waiting w where w.repo = e.repo))
			returning issue_key
		)
		select pg_notify('dispatch_check_states_owed', '') from owe`, issue, repos, branches, bases)
	return err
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
// names it, and the conflict worker answers that from does not carry to it across merges of base.
// unknown is true when GitHub's head of branch is not base, the recorded base the read would use.
func (g *GateReader) ordinaryTaskHead(ctx context.Context, issue, repo, base, branch, from, head string) (ordinary, unknown bool, err error) {
	var carried bool
	if err := g.s.Deps.Store.Pool.QueryRow(ctx, `select exists (select from workflow_task_carried_heads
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
	tip, err := g.s.Deps.GitHub.Branch(ctx, token, owner, name, branch)
	if err != nil || tip != base {
		return false, err == nil, err
	}
	carries, err := g.acceptanceCarries(ctx, issue, repo, base, []conflicts.ForwardMergePair{{From: from, To: head}})
	return err == nil && !carries, false, err
}

// returnTaskHead writes the return under the issue lock. It makes no GitHub or conflict-worker
// read. It compares only stored rows with what the reads of ordinaryTaskHead were made from: the
// workflow and the producer's report, the open head on the default branch, the recorded base, and
// the carries of the head. moved is true when one of those rows changed since the reads; it then
// writes nothing.
func (g *GateReader) returnTaskHead(ctx context.Context, issue, repo string, number int, head, base string, producer *workflowstore.TaskAttempt) (moved bool, err error) {
	tx, err := g.s.Begin(ctx)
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
	var stored, storedBase string
	var carried bool
	err = tx.QueryRow(ctx, `
		select h.head_sha, b.base_sha, exists (select from workflow_task_carried_heads c
			where c.issue_key = h.issue_key and c.head_sha = h.head_sha)
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo) and b.default_branch = h.base_ref
		where h.repo = $1 and h.number = $2 and h.issue_key = $3 and h.state = 'open' and h.attribution_complete`,
		repo, number, issue).Scan(&stored, &storedBase, &carried)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stored != head || storedBase != base || carried {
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
