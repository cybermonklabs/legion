package workflow

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var errForwardReadLingering = wait.New("the tree is lingering; the waiting rerun's forward read is still owed")

// ReadForward queues the read a pass of task waits for (the workflow core's read_forward): of the
// task's own open pull request at head to, whether only merges of main lead from from to it
// (record.ForwardMergeRead.Carry), unless the pull request already holds an observation of that
// pair whose answer Dispatch read and decided (dispatch.ForwardMergeAnswer.Carries). A
// pending read of this pair takes the waiting entry without another outbox row. A report
// that needs a different pair can replace an earlier pending read.
// The core asks again until it has an answer. Retry a read that left the outbox
// without an answer or whose answer decides nothing.
func (e *Engine) ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string, rerun record.ForwardRerun) error {
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil || own == nil || own.State != record.PullRequestOpen || own.HeadSHA != to || from == "" || own.Base == "" {
		return err
	}
	prior := own.ForwardRead
	if prior != nil && (prior.Head != to || prior.BaseBranch != own.Base || prior.Generation != issue.Generation) {
		prior = nil
	}
	attach := false
	if prior != nil {
		// A pass can replenish a missing outbox row, but it cannot replace a waiting report.
		if rerun.Entry == 0 && prior.Rerun != nil {
			from, rerun = prior.From, *prior.Rerun
		}
		if _, kept := prior.Previous[from]; kept || prior.From == from && answerDecided(prior.Answer) {
			return nil
		}
		if read := prior; read.Carry && read.Answer == nil {
			queued, err := e.store.ForwardMergeReadQueued(ctx, tx, issue.Key, read.ID)
			if err != nil {
				return err
			}
			if queued {
				switch {
				case rerun.Entry == 0:
					return nil
				case prior.From == from:
					if prior.Rerun != nil && *prior.Rerun == rerun {
						return nil
					}
					attach = true
				}
			}
		}
	}
	prs, err := e.store.TaskPullRequests(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Repo == own.Repo && pr.Number == own.Number })
	if at < 0 {
		return nil
	}
	pr := prs[at]
	if attach {
		read := *prior
		read.Rerun = &rerun
		pr.ForwardRead = &read
		return e.putPullRequest(ctx, tx, pr)
	}
	read := record.ForwardMergeRead{ID: uuid.NewString(), Generation: issue.Generation, Task: pr.Task, Repo: pr.Repo,
		Number: pr.Number, BaseBranch: pr.Base, From: from, Head: to, Carry: true}
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: read}
	if rerun.Entry != 0 {
		pr.ForwardRead.Rerun = &rerun
	}
	if prior != nil {
		pr.ForwardRead.Previous = prior.Previous
		if prior.From != "" && prior.Answer != nil {
			if carries, decided := prior.Answer.Carries(); decided {
				if pr.ForwardRead.Previous == nil {
					pr.ForwardRead.Previous = make(map[string]bool)
				}
				pr.ForwardRead.Previous[prior.From] = carries
			}
		}
	}
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

// answerDecided says whether a forward-merge answer is held and decides whether only merges of
// main lead between its pair (dispatch.ForwardMergeAnswer.Carries).
func answerDecided(answer *dispatch.ForwardMergeAnswer) bool {
	if answer == nil {
		return false
	}
	_, decided := answer.Carries()
	return decided
}

// requeueForwardRerun follows the report, not the head the daemon last tried to read.
// The new ID fences an in-flight answer even if the pair did not change.
func (e *Engine) requeueForwardRerun(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, prior *record.ForwardRead) error {
	read := prior.ForwardMergeRead
	read.ID, read.Head, read.BaseBranch = uuid.NewString(), pr.HeadSHA, pr.Base
	next := &record.ForwardRead{ForwardMergeRead: read, Rerun: prior.Rerun}
	if read.Head == prior.Head && read.BaseBranch == prior.BaseBranch {
		next.Previous = prior.Previous
	}
	pr.ForwardRead = next
	return e.enqueue(ctx, tx, pr.Issue, read)
}

// forwardMergeComputed records the answer. A completed observation is immutable.
// Only an answer a current rerun's report asked for can wake or replace that run.
func (e *Engine) forwardMergeComputed(ctx context.Context, tx pgx.Tx, fact intake.ForwardMergeComputed) (intake.Result, error) {
	pr, err := forwardMergeReadAt(ctx, e.store, tx, e.store.TaskPullRequests, fact.Issue, fact.Read)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logOnCommit(ctx, "workflow: a forward-merge answer no longer applies; the read it answers was superseded, answered or left merging",
			"issue", fact.Issue, "pullRequest", fact.Read.Number, "read", fact.Read.ID, "head", fact.Read.Head)
		return intake.Result{}, nil
	}
	read := *pr.ForwardRead
	if read.Rerun != nil && !answerDecided(&fact.Answer) {
		if err := e.requeueForwardRerun(ctx, tx, pr, &read); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.putPullRequest(ctx, tx, *pr)
	}
	read.Answer = &fact.Answer
	waiter := read.Rerun
	read.Rerun = nil
	read.Clean = fact.Answer.Clean()
	pr.ForwardRead = &read
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if waiter != nil {
		return intake.Result{}, e.coreEvents.ForwardAnswered(ctx, tx, fact.Issue, read.ID, coreworkflow.ReadForward{
			Task: read.Task, From: read.From, To: read.Head,
			Rerun: coreworkflow.ForwardRerun{Place: waiter.Place, Entry: waiter.Entry, Role: waiter.Role, Claim: waiter.Claim},
		})
	}
	return intake.Result{}, nil
}

// ForwardMergeReadAt is the executor's read-only fence for a queued forward-merge read. It loads
// each task's pull request as its row alone (record.Store.TaskPullRequestRows), since the executor
// writes nothing of the pull request back, and rejects closed, moved-away, superseded and answered
// observations, including an ABA return to the same head, and, but for a Carry read, observations
// of an issue that no longer stands in merging.
// If a rerun is still waiting when its tree lingers, an error keeps the outbox row queued.
func ForwardMergeReadAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, row record.ForwardMergeRead) (*record.PullRequest, error) {
	return forwardMergeReadAt(ctx, store, tx, store.TaskPullRequestRows, key, row)
}

// forwardMergeReadAt is the common fence for ForwardMergeReadAt (read-only, TaskPullRequestRows)
// and Engine.forwardMergeComputed (which writes the pull request back, TaskPullRequests). The read
// names its pull request by repository and number, so a linked pull request of another
// repository that carries the same number is never the row the read is about.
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
	s, err := pullRequestScope(ctx, store, tx, *issue, *pr)
	if err != nil || !row.Carry && !record.StandsIn(s.issue, phase.Merging) {
		return nil, err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return nil, err
	}
	if lingers {
		if pr.ForwardRead.Rerun != nil {
			return nil, errForwardReadLingering
		}
		return nil, nil
	}
	return pr, nil
}
