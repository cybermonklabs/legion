package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readForwardMerge follows mergeForwardLanded on a synchronize or changed-head reopen. It keeps
// that handler's ask, messages and ordering intact, and queues only the new record-only read.
// A later observation replaces the pending identity, so an in-flight old answer cannot apply.
// It is the engine's own trigger of the read, which S3 deletes with the engine's review round,
// in the change that raises the core's widened pull_request event at a synchronize: the core's
// read_forward (ReadForward) is then the one ask. Until then an answer of this read reaches the
// core, which takes only an answer of the comparison it asked (forwardOn).
func (e *Engine) readForwardMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if !record.StandsIn(s.issue, phase.Merging) || pr.State != record.PullRequestOpen || pr.HeadSHA == "" {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	from := ""
	if decision := reviewer.Decision; decision != nil && decision.State == "approved" &&
		(!decision.Person || reviewer.Completed() && reviewer.HandoffCommit == decision.Head) {
		from = decision.Head
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: s.issue.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: from, Head: pr.HeadSHA}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, read)
}

// ReadForward queues the comparison of a forward merge the workflow core asks (its read_forward
// effect; INFRA-3570 S3, LEGION's Q4): from the approved head from to head on base, of the open pull
// request repo#number of issue. The core, not the engine, decides when it is owed and from which
// head (approvalOnHead), and opens its obligation. An ask whose pull request has closed or moved
// past head queues nothing: the core's next ask moots it, and its obligation tells the issue's
// architect if no ask follows. A later ask replaces the pending identity, so an in-flight old
// answer cannot apply (forwardMergeReadAt).
func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue, repo string, number int, from, head, base string) error {
	stood, err := e.store.Issue(ctx, tx, issue)
	if err != nil || stood == nil {
		return err
	}
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != head {
		return err
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: stood.Generation, Task: pr.Task,
		Repo: pr.Repo, Number: pr.Number, BaseBranch: base, From: from, Head: head}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, read)
}

// forwardMergeComputed records the answer and hands it to the workflow core, the comparison's
// answer of the widened pull_request event (CoreEvents.Forward, cause forward; INFRA-3570 S3). The
// core alone decides what it comes to: the approval carried to the head and its obligation closed
// answered, or ended. The engine queues no message and changes no approval. A completed
// observation is immutable.
func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	pr, err := forwardMergeReadAt(ctx, e.store, tx, e.store.TaskPullRequests, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies; the read it answers was superseded, answered or left",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	read := *pr.ForwardRead
	read.Answer = &fact.Answer
	read.Clean = fact.Answer.Clean()
	pr.ForwardRead = &read
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.coreEvents.Forward(ctx, tx, fact.Issue, "forward:"+fact.Read.ID, pr.Task, *pr, workflowcore.Forward{
		From: fact.Read.From, Head: fact.Read.Head, Base: fact.Read.BaseBranch, Read: fact.Answer.Read, Carries: read.Clean,
		Authors: fact.Authors})
}

// ForwardMergeReadAt is the executor's read-only fence for a queued forward-merge read. It loads
// each task's pull request as its row alone (record.Store.TaskPullRequestRows), since the executor
// writes nothing of the pull request back, and rejects closed, moved-away, superseded and answered
// observations, including an ABA return to the same head.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	return forwardMergeReadAt(ctx, store, tx, store.TaskPullRequestRows, key, row)
}

// forwardMergeReadAt is the common fence for ForwardMergeReadAt (read-only, TaskPullRequestRows)
// and Engine.forwardMergeComputed (which writes the pull request back, TaskPullRequests). The read
// names its pull request by repository and number, so a linked pull request of another
// repository that carries the same number is never the row the read is about. It reads no phase:
// the workflow core asks the comparison wherever the approval of the task's own pull request
// stands, at reviewing as at merging (S3; R27: a forward merge of main starts no review round
// again), and judges itself whether the answer still applies (forwardOn).
func forwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx,
	rows func(context.Context, pgx.Tx, string) ([]record.PullRequest, error),
	key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != row.Generation {
		return nil, err
	}
	prs, err := rows(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool {
		return pr.Number == row.Number && pr.Repo == row.Repo
	})
	if at < 0 {
		return nil, nil
	}
	pr := &prs[at]
	if pr.State != record.PullRequestOpen || pr.Task != row.Task || pr.Base != row.BaseBranch ||
		pr.HeadSHA != row.Head || pr.ForwardRead == nil {
		return nil, nil
	}
	if read := pr.ForwardRead; read.ForwardMergeRead != row || read.Answer != nil {
		return nil, nil
	}
	if lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree); err != nil || lingers {
		return nil, err
	}
	return pr, nil
}
