package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// takeOwedMerge makes the implementer's owed merge forward of the head the fix of pass opens at the
// fix's own work, in the transaction that opens it (openFix), before its job is read or its task
// is delivered: an ask of that head to the implementer that has not landed (owedMerge) takes the
// fix's name (record.MergeForward.Fix). The fix's task tells it to make that merge first, in its
// own working copy, and push it with its one end push (fixTask), so the fix stays the one writer
// of the task's branch: the ask's own messages end undelivered (leftMergeForwardAt), its landing
// is the fix's (mergeForwardLanded), and no completion fence is made of it (mergedForwardRefusal).
func (e *Engine) takeOwedMerge(ctx context.Context, tx pgx.Tx, pass *fixPass, number int) error {
	if owedMerge(pass.pr, pass.head) == nil {
		return nil
	}
	taken := *pass.pr.MergeForward
	taken.Fix = &record.MergeForwardFix{Generation: pass.issue.Generation, Task: pass.w.Task, Number: number}
	pr := *pass.pr
	pr.MergeForward = &taken
	if err := e.putPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	pass.pr = &pr
	e.logOnCommit(ctx, "workflow: a fix takes the merge forward its implementer owes", "issue", pass.issue.Key, "task", pass.w.Task,
		"fix", number, "pullRequest", pr.Number, "head", taken.Head, "base", taken.Base, "askedIn", taken.Phase)
	return nil
}

// reviewBesideFix is ReviewBesideFix of issue as the fact's transaction holds it.
func (e *Engine) reviewBesideFix(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil || !w.Stored {
		return "", err
	}
	step, ok := standingStep(w, issue)
	if !ok || step.typ != plan.TypeReview || step.place.Kind != record.PlaceStep {
		return "", nil
	}
	start, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
	if err != nil || start.Run != record.RunOpen || start.StartCommit == "" {
		return "", err
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fix.StartedAt == nil || start.BesideFix != fix.Fix {
		return "", err
	}
	if fix.State != record.FixRunning {
		pr, err := e.store.PullRequest(ctx, tx, issue.Key)
		if err != nil {
			return "", err
		}
		if _, head := taskHead(pr); head == "" || head != fix.EndHead {
			return "", nil
		}
	}
	return start.StartCommit, nil
}

// ReviewBesideFix is the commit the running review step of issue's task started at, where the
// task's latest fix (record.Store.LatestFix) has started, ran beside that step's run, and the
// task's branch stands where that fix left it. The step started while the fix read its job or ran
// (bindBesideFix), or the fix started while the step ran (tellStepsOfFix); both are marked on the
// step's start (record.StepStart.BesideFix), so no clock decides it. It is "" otherwise: an issue
// with no record or no plan rows, one that stands in no step of type review, a run of that step
// that has ended or names no start commit, a task whose latest fix has not started, a step that
// started after that fix ended, and a head no fix made.
//
// Only while a fix runs does the fix alone push to the task's branch (fixPushSentence,
// tellStepsOfFix), so only then is a head that moved since the step's start the fix's. Once the
// fix has ended, the one head it answers for is the head it ended at: anyone may push after that,
// a person among them, and such a push is no fix's. So a head that is neither the running fix's
// nor the ended fix's own end leaves the review step beside no fix, and the round goes on as it
// does without one: the push asks the reviewer for a review of that head (reaskRound), and a
// review of the commit the step started at is refused there (refusesRound, settleRound).
//
// Where the head is the fix's, the review of the commit the step started at decides the step
// (refusesRound, settleRound), the commit the reviewer read moves to it
// (record.PhaseRow.ReviewedHead), and the fix's own push re-asks no round (reaskRound). The
// daemon's read of a pull request's reviews reads it in the transaction that reads the reviewer's
// session, before it judges one (RefusesRound), so both judge a review beside a fix alike.
func (e *Engine) ReviewBesideFix(ctx context.Context, tx pgx.Tx, issue string) (string, error) {
	recorded, err := e.store.Issue(ctx, tx, issue)
	if err != nil || recorded == nil {
		return "", err
	}
	return e.reviewBesideFix(ctx, tx, *recorded)
}

// stepStanding is where the work of the worker of issue's phase stands on w (standingPart), with
// the daemon's lines of a fix and of the task's CI after the standing's own (fixLines): a step
// beside a fix that reads its job or runs is told the fix's, and an implementation step of a task
// that takes a fix the checks that fail at the head. A transition's start (start), a held phase's
// retry (restart) and every resume (resumeTaskOn) compose their task from it, so each of those
// starts of a step beside a fix carries the same lines. A parent's return out of awaiting_children
// (ReturnFromChildren) composes its task from standingPart alone, so it carries none of them.
func (e *Engine) stepStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (Standing, error) {
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return Standing{}, err
	}
	beside, err := e.fixLines(ctx, tx, issue, w)
	if err != nil {
		return Standing{}, err
	}
	at.lines += beside
	return at, nil
}
