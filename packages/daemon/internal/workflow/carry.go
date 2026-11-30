package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A head that moves past review. A check run belongs to one commit, so a head a push leaves has no
// legion-verdict until the review steps' verdicts name it, and a testing step passes at that head
// only by the check states Dispatch publishes there. The daemon asks no agent for its verdict at
// such a push: the agent of a review step that has passed sends it with review_verdict at the new
// head (reviewVerdict).

// reviewVerdict applies the verdict past review (intake.ReviewVerdict, which the review-verdict
// route queues): the approve or changes, at the head the pull request moved to once a review step
// of the issue's task has passed, of the agent of a review step of that task that has passed, by
// the walk (reviewStep.passed), as the step's record names it (reviewSteps): the reviewer, or the
// architect that ran the owner's acceptance. It records that step's verdict at that head
// (recordVerdict), whose write of legion-verdict the fact's commit asks for (askMergeState). It
// writes no handoff, makes no completion and moves no phase.
//
// Every judgement of the call is made here, under the fact's lock, each refusal recording nothing:
// a claim the record names the agent of no review step of the issue's task
// (VERDICT_CALLER_FORBIDDEN), a caller whose own step has not passed (VERDICT_NOT_PAST_REVIEW), a
// lingering tree (TREE_LINGERING), and a head the pull request has moved off
// (VERDICT_HEAD_NOT_CURRENT): the record's own head and never GitHub's. The step the issue stands
// in has not passed, so its agent's verdict is refused here too: the reviewer's in reviewing is its
// completion's, and the owner's in accepting is its sign_off or its move back out of accepting.
func (e *Engine) reviewVerdict(ctx context.Context, tx pgx.Tx, fact intake.ReviewVerdict) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	w, err := e.walk(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	steps, err := e.reviewSteps(ctx, tx, *issue, w)
	if err != nil {
		return intake.Result{}, err
	}
	step, ok := stepOfAgent(steps, fact.Claim)
	if !ok {
		return intake.Result{Refusal: &intake.Refusal{Status: 403, Code: "VERDICT_CALLER_FORBIDDEN", Message: fmt.Sprintf(
			"review_verdict is the verdict of the agent of a review step of %s's task, as its step record names it, and %s; this call is claim %s's. An architect that ran a child's acceptance names that child as issue; nothing was recorded",
			issue.Key, agentsOf(steps), fact.Claim)}}, nil
	}
	if !step.passed(w, *issue) {
		return refused("VERDICT_NOT_PAST_REVIEW", fmt.Sprintf(
			"%s stands in %s, and step %d, this claim's, has not passed: review_verdict is the verdict of a review step's agent on a head that moved after that step passed, and the step that runs now takes its verdict by its own call, the reviewer's completion or the owner's sign_off or request_backward_move; nothing was recorded",
			issue.Key, record.StandsAt(*issue), step.place.Place)), nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return refusedLingering(*issue, "the verdict past review"), err
	}
	pr, err := e.store.PullRequest(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil || pr.HeadSHA != fact.Commit {
		current := "the daemon records no pull request for " + issue.Key
		if pr != nil {
			current = fmt.Sprintf("the head of %s's pull request #%d is %s", issue.Key, pr.Number, pr.HeadSHA)
		}
		return refused("VERDICT_HEAD_NOT_CURRENT", fmt.Sprintf(
			"this verdict is on %s, and %s: read that head and send the verdict on it; nothing was recorded", fact.Commit, current)), nil
	}
	if err := e.recordVerdict(ctx, tx, issue.Key, pr, step.place, fact.Claim, fact.Verdict, fact.Commit); err != nil {
		return intake.Result{}, err
	}
	// A step's verdict is the record changing, so the issue moved (the rule in dispatchIssue), as
	// at the completion that records a review step's verdict (handoff).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	// The summary is the agent's own word on why, which nothing else of the daemon reads, so it is
	// recorded here with the verdict.
	e.logOnCommit(ctx, "workflow: recorded a review step's verdict past review", "issue", issue.Key, "tree", issue.Tree,
		"phase", record.StandsAt(*issue), "step", step.place.Place, "agent", fact.Claim, "verdict", fact.Verdict, "commit", fact.Commit,
		"summary", fact.Summary)
	return intake.Result{}, nil
}
