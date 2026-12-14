package workflow

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readForwardMerge queues, after a synchronize or a changed-head reopen that leaves behind the
// head whose standing a merge of the base decides (carryFrom), the read of whether every commit
// pr's new head adds over that head and its base lacks merges the base forward. Until the read
// answers, an approval of that head waits rather than being set aside (classify.ApprovalSetAside),
// and an answer that carries makes it stand at the new head (classify.ApprovalStands), or, for a
// task whose steps passed, lets the task finish there (PassStandsAt). A head with nothing behind it, that
// head itself and a pull request that names no base read nothing. It follows mergeForwardLanded,
// whose ask and messages it leaves as they are. A later read replaces the pending identity, so an
// in-flight old answer cannot apply.
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if pr.State != record.PullRequestOpen || pr.HeadSHA == "" || pr.Base == "" {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	from, err := e.carryFrom(ctx, tx, s, *pr)
	if err != nil || from == "" || from == pr.HeadSHA {
		return err
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, read)
}

// carryFrom is the head whose standing at pr's head a merge of the base forward decides, "" for
// none: on the own pull request of a task whose last pass waits for its attestations
// (waitsForAttestation), the head that pass recorded (record.PlanTask.JoinedHead), where the
// finishing check reads from too (PassStandsAt), so a chain of merges of the base carries in one
// read; otherwise, where the task stands at its reviewer's step or after it (approvalCarries), the
// head its review approved (approvedHead).
func (e *Engine) carryFrom(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (string, error) {
	if task, waits := waitsForAttestation(s); waits && !pr.Linked {
		return task.JoinedHead, nil
	}
	if !approvalCarries(s) {
		return "", nil
	}
	return e.approvedHead(ctx, tx, s, pr)
}

// readOwed says whether a forward read of pr is owed where s's task stands: on its own pull request
// while its last pass waits for its attestations (waitsForAttestation), or where an approval of it
// carries (approvalCarries).
func readOwed(s TaskScope, pr record.PullRequest) bool {
	_, waits := waitsForAttestation(s)
	return waits && !pr.Linked || approvalCarries(s)
}

// waitsForAttestation is s's task where its last own-step pass waits for the attestations of its
// work in a plan of attested tasks: its steps passed (record.TaskPassed), or it holds its merge
// for them (record.StepWaitAttestation). These are the tasks the ancestry read of the head the
// pass stands at serves (outbox's readTaskAttestations).
func waitsForAttestation(s TaskScope) (record.PlanTask, bool) {
	if s.plan == nil || !s.plan.TaskAttestations {
		return record.PlanTask{}, false
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	return task, ok && task.JoinedHead != "" &&
		(task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation)
}

// approvalCarries says whether s's task stands where a merge of the base forward carries its
// review's approval: at its reviewer's step or a place after it, its retro and its merge included,
// a hold counting as the place it is held from. Before that step no approval of the task's work
// stands to carry.
func approvalCarries(s TaskScope) bool {
	review, reviewed := s.walk.placeOfRole(claim.RoleReviewer)
	place, placed := s.walk.placeIn(s.placedAt())
	return reviewed && placed && place.Rank() >= review.Rank()
}

// approvedHead is the head the review of pr's round approved, "" for none: the decision on the
// reviewer's row for the task's own pull request, and for a pull request the issue links the
// decision it holds of its own (record.PullRequest.ReviewDecision), as the round judges each
// (reviewRound). Who approved is the round's to weigh; the read asks only what the commits since
// that head are.
func (e *Engine) approvedHead(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (string, error) {
	decision := pr.ReviewDecision
	own := !pr.Linked
	if !own {
		ownPR, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return "", err
		}
		own = e.roundsOwn(ownPR, pr)
	}
	if own {
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return "", err
		}
		decision = reviewer.Decision
	}
	if decision == nil || decision.State != "approved" {
		return "", nil
	}
	return decision.Head, nil
}

// forwardMergeComputed records the answer of a read the record still owes (forwardMergeReadAt),
// once: a completed read is immutable. The answer can make the approval stand at the head or set
// it aside, so the task's review round, where it stands in reviewing, is judged again on it
// (reaskRound): a carried approval waits on GitHub's answer for the head, its own checks
// included, and a set-aside one is told stuck. An answer that carries the last pass of a task
// whose steps passed lets the task finish at the head (PassStandsAt). It queues no message and
// moves nothing anywhere else, and the merge-forward ask is left as it is.
func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	pr, s, err := forwardMergeReadAt(ctx, e.store, tx, e.store.PullRequestByNumber, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies; the read it answers was superseded or answered, or its task left the review",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	prior := *pr
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	pr.ForwardRead = &read
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.reaskRound(ctx, tx, s, pr, prior, byForwardMerge)
}

// ForwardMergeReadAt is the executor's read-only fence for a queued forward-merge read. It reads
// the pull request as its row alone (record.Store.PullRequestRowByNumber), since the executor
// writes nothing of the pull request back, and rejects closed, moved-away, superseded and answered
// reads, including an ABA return to the same head.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	pr, _, err := forwardMergeReadAt(ctx, store, tx, store.PullRequestRowByNumber, key, row)
	return pr, err
}

// forwardMergeReadAt is the common fence for ForwardMergeReadAt (read-only, PullRequestRowByNumber)
// and Engine.forwardMergeComputed (which writes the pull request back, PullRequestByNumber), with
// the scope of the pull request's task. The read is owed while its task stands where it was queued
// for (readOwed) in a tree that does not linger. The read names its
// pull request by repository and number, as the record keys it, so a pull request the issue links
// is found as a task's is, and one recorded for another issue is never the row the read is about.
func forwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx,
	byNumber func(context.Context, pgx.Tx, string, int) (*record.PullRequest, error),
	key string, row record.ForwardMergeRead) (*record.PullRequest, TaskScope, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != row.Generation {
		return nil, TaskScope{}, err
	}
	pr, err := byNumber(ctx, tx, row.Repo, row.Number)
	if err != nil || pr == nil || pr.Issue != key {
		return nil, TaskScope{}, err
	}
	if pr.State != record.PullRequestOpen || pr.Task != row.Task || pr.Base != row.BaseBranch ||
		pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, TaskScope{}, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, TaskScope{}, nil
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil || !readOwed(s, *pr) {
		return nil, TaskScope{}, err
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return nil, TaskScope{}, err
	}
	return pr, s, nil
}
