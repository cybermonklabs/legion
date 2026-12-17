package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The end of a fix, and the way after it. The implementer's completion or move back of the fix
// ends it (fixCompleted, fixMovedBack, endFix). A step that ends while the fix is open, or after it
// ended with its way not taken, moves the task as besideFix decides. Once no step of the task
// runs, the way after the fix decides which steps run again (fixWayOf, afterFix, moveFromHold).

// fixMovedBack applies the implementer's move back while it runs fix fact.Fix: the fix's report of
// a failure, taken whatever phase the issue stands in. It ends the fix failed at the task's head,
// returning the task to the step the move names, which stands before the fix's own step on the
// task's walk; the issue does not move now, since the step beside the fix goes on. It is refused
// BACKWARD_REFUSED, changing nothing, where the fix it names runs no more, where the step it names
// is not before the fix's, and where the pull request has merged, and it is refused as every move
// back is for a reason Dispatch would refuse and on a lingering tree.
func (e *Engine) fixMovedBack(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.BackwardMove) (intake.Result, error) {
	w, fix, err := e.fixNamed(ctx, tx, issue, fact.Fix)
	if err != nil {
		return intake.Result{}, err
	}
	if fix == nil {
		return refused("BACKWARD_REFUSED", fmt.Sprintf("the implementer's move of %s to %s names fix %d of task %s, which runs no more, so it changed nothing",
			issue.Key, fact.To, fact.Fix, w.Task)), nil
	}
	to, ok := w.PlaceOf(fact.To)
	if !ok || to.Kind != record.PlaceStep || to.Position >= fix.Place {
		return refused("BACKWARD_REFUSED", fmt.Sprintf("a fix's move back is its report of a failure, which returns task %s of %s to a step before the fix's own, step %d; %s is no such step, so the implementer's move of fix %d changed nothing",
			w.Task, issue.Key, fix.Place, fact.To, fix.Fix)), nil
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return intake.Result{}, err
	}
	if pr != nil && pr.State == record.PullRequestMerged {
		return refused("BACKWARD_REFUSED", fmt.Sprintf("the implementer's move of fix %d of %s to %s changed nothing: its pull request has merged; a merged change never moves back",
			fix.Fix, issue.Key, fact.To)), nil
	}
	if code, why := backwardReasonRefusal(phase.Implementing, fact.To, mover{role: claim.RoleImplementer}, fact.Reason); code != "" {
		return refused(code, why), nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(issue, fmt.Sprintf("the implementer's move of fix %d to %s", fix.Fix, fact.To)), nil
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	_, head := taskHead(pr)
	return intake.Result{}, e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultFailed, ReturnedTo: &to.Position}, head)
}

// besideFix takes, in place of the row transition found, a move of a task whose latest fix is open
// or has ended with its way not taken, and answers whether it took the move; every other move is
// the row's.
//
// Beside an open fix, a step that passed moves the task on as the row says. A step that failed
// starts no step: its run ends failed, returning to the step the row returns to; where that step
// is the fix's own, the fix takes the report (GotReport) and the implementer is told of it, and
// otherwise the fix keeps the earliest step the task returns to (ReturnTo). The task is then held
// for its fix from the phase of the step that failed, which keeps that phase's slot, stops no
// claim, and moves nothing: the way after the fix makes the move (afterFix).
//
// After a fix ended while another step ran, the step that ends now has its end written as the row
// would write it, a failure's return kept on the fix, and then afterFix decides the way in place
// of the row, which it makes itself where each step keeps its result. So no step starts, and no
// retro starts, before the way is decided.
//
// Either way a review that requested changes (TriggerReviewRejected) counts its round here, as
// transition counts it: any other move back, a reviewer's request_backward_move among them,
// counts none. Its return is counted by the way after the fix, which is the one return. A move the
// way after a fix makes itself is the row's (wayMove).
func (e *Engine) besideFix(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace, row Row,
	handoff record.PhaseRow, pr *record.PullRequest, why moveWhy) (bool, error) {
	issue, w := s.issue, s.walk
	if _, way := ctx.Value(wayMoveKey{}).(wayMove); way || !w.Stored {
		return false, nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fixWay(fix.Way) != wayPending {
		return false, err
	}
	open := fix.State == record.FixReading || fix.State == record.FixRunning
	_, returns := endOf(trigger)
	step, stands := standingStep(s)
	if (open && !returns) || !stands {
		return false, nil
	}
	if trigger == TriggerReviewRejected {
		if err := e.recordRound(ctx, tx, issue, w, pr, nil); err != nil {
			return false, err
		}
	}
	end := endOfTransition(w, trigger, step.at, placeNamed(row.ToPlace, row.To), handoff)
	// The failed step's branch beside the fix is the one its run was bound to, read before the run
	// ends.
	run, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
	if err != nil {
		return false, err
	}
	gotReport := false
	if end.ReturnedTo != nil {
		if gotReport = open && *end.ReturnedTo == fix.Place; gotReport {
			fix.GotReport = true
			// A fix that still reads its job has raised no entry, so no message can name it: the
			// report waits on the fix's row, and the task of its start speaks it (fixTask).
			if fix.State == record.FixReading {
				fix.Reports += " " + reportSentence(step, handoff, run.PushBranch)
			}
		} else {
			fix.ReturnTo = earlierReturn(fix.ReturnTo, *end.ReturnedTo)
		}
		if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
			return false, err
		}
	}
	if ran && run.Mark == record.RunOpen {
		drawn, err := e.variantOf(ctx, tx, issue.Key)
		if err != nil {
			return false, err
		}
		if _, err := e.endRun(ctx, tx, run, end, func(ended record.Run) record.StepRecord {
			return stepWrite(issue, drawn, step.place, step.role, step.typ, string(ended.Claim), ended.Ref.Starts())
		}); err != nil {
			return false, err
		}
	}
	if !open {
		return true, e.afterFix(ctx, tx, issue, w, &rowMove{trigger: trigger, target: target, handoff: handoff, pr: pr, why: why})
	}
	if gotReport && fix.State == record.FixRunning {
		if err := e.reportToFix(ctx, tx, issue, w, *fix, step, handoff, pr, run.PushBranch); err != nil {
			return false, err
		}
	}
	// The task is held for its fix from the phase of the step that failed (holdTask), which keeps
	// that phase's slot, and the issue is written where its tasks put it (putScope): held for a plan
	// of one task, and for a plan of several only where no other task runs. left is where the issue
	// stood before, as the one writer last wrote it, which dates a hold that puts it in held.
	from, left := s.at(), issue.Phase
	if err := e.holdTask(ctx, tx, &s, record.HoldForFix); err != nil {
		return false, err
	}
	written, err := e.putScope(ctx, tx, &s)
	if err != nil {
		return false, err
	}
	if heldAsWritten(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: a failed step beside a fix waits for the fix", "issue", issue.Key, "task", w.Task, "fix", fix.Fix,
		"from", from, "trigger", trigger, "gotReport", gotReport, "returnTo", fix.ReturnTo)
	return true, nil
}

// reportToFix gives fix, which runs, the report of step (reportSentence): one step-report row to
// the implementer, for the fix's work (its number and entry), so the outbox wakes a released fix
// and finishes the row undelivered once the fix ended.
func (e *Engine) reportToFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix record.TaskFix, step standing, handoff record.PhaseRow,
	pr *record.PullRequest, branch string) error {
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: claim.RoleImplementer, row: issue.Key}}, nil, nil)
	if err != nil {
		return err
	}
	body := reportSentence(step, handoff, branch)
	number := 0
	if pr != nil {
		number = pr.Number
	}
	for _, to := range addressed {
		if err := e.enqueue(ctx, tx, to.issue, record.CINews{Purpose: record.CINewsStepReport, Role: string(to.token), Generation: issue.Generation,
			Task: w.Task, Repo: prRepo(issue, pr), PullRequest: number, Head: fix.Head, Reader: fixReader(fix),
			Branch: branch, Body: body}); err != nil {
			return err
		}
	}
	return nil
}
