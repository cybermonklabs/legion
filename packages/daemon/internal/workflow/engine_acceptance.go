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

// endChildWords is the sentence on a status the daemon has not taken yet, then the rules for
// ending a child (record.StatusNotTakenYet, record.EndChildRule), which close_root's refusals over
// children (endChildrenFirst) and the notice of a merge into another issue's branch
// (otherIssueBaseReason) carry.
const endChildWords = record.StatusNotTakenYet + " " + record.EndChildRule

// endRootWords is who ends a root whose merge moves nothing, a merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase): the end of the notice of that merge
// (otherIssueBaseReason) and of a carried root's task in merging (writeCarriedPhase).
const endRootWords = "A person closes the root issue. `close_root` refuses it once its phase has started."

// otherProjectChild is what close_root's refusal over an open Dispatch child says of a child of
// another project, which counts as an open child of the root though no act of the root's tree
// moves it.
const otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

// signOff is the architect's acceptance of the step before it: it moves the issue from accepting
// to the task's next step, or to merging, with the retro beside it, where the acceptance is the task's last step (the default
// steps), and starts that step's role told the report of the step the owner accepted: the handoff
// on the phases row of the role of the step before accepting, with the pull request. An issue with
// no plan rows walks today's line, where that step is the review, so its retro is told the
// review's handoff, as the approval told it before acceptance existed. Outside accepting it
// changes nothing and says so.
//
// No work under the issue refuses the sign-off: neither an issue beneath it in the workflow, nor a
// root resting on its approval, nor an open Dispatch child; only the issue's close waits for its
// children. It is accepted on a head that need not carry its
// children's merges, once each check a role runs has a pass at that head whose observed line names
// a base commit that carries every needed child's merge, and no base carries that merge before the
// child merges: accepted first, the parent would reach retro and the merge with no check of it run
// on its children's work. The judgement is SignOffRefusal's, which the sign_off route asks first
// in a read-only transaction of its own, before it writes anything in Dispatch.
//
// An issue no task of which stands at accepting is refused SIGNOFF_OUTSIDE_ACCEPTING, naming the
// issue's phase; a run with no plan rows stands at accepting only in that phase (actScope). The
// sign-off is of the task it names or the one task at accepting, read on that task's scope,
// whatever the plan's count of tasks; a call naming no task while two or more stand there is
// refused TASK_REQUIRED, and one naming a task not at accepting, or any task of a run with no plan
// rows, is refused TASK_NOT_AT_PHASE, each changing nothing.
func (e *Engine) signOff(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, fact.Task)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	view, w := s.issue, s.walk
	issue = &view
	accepted, err := acceptedRoleOn(*issue, w)
	if err != nil {
		return intake.Result{}, err
	}
	report, err := e.phaseRowOn(ctx, tx, *issue, w, accepted)
	if err != nil {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	// A sign-off that accepts the issue is taken, so the acceptance its route sent is recorded: the
	// set-back of retro the route queued before its write, and any session's set-back of a retro,
	// which the acceptance now stands for, are dropped in this transaction (the API's queueSetBack),
	// so no release, an earlier one after a rollback included, writes them. A sign-off its plan moves
	// to a later step accepts nothing and keeps them: a session's retro is still set back.
	if signOffAccepts(s, pr) {
		if err := e.store.DropSetBacksOver(ctx, tx, issue.Key, PhaseStatus(phase.Retro)); err != nil {
			return intake.Result{}, err
		}
	}
	// The move into merging this sign-off owes takes the obligation (followsSignOff), wherever it
	// comes: the next move, one past later steps, or a held parent's release. The obligation keeps
	// this fact's moment, which the workflow core reads as the moment the acceptance step's work
	// completed (the adapter's rows).
	place, _ := w.PlaceOf(phase.Accepting)
	if err := e.store.MarkSignedOff(ctx, tx, s.taskID, place, e.now()); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, report, pr, "")
}

// acceptedRoleOn is the role of the step the owner's acceptance of issue accepts on w, the walk of
// its run: the step before the acceptance's place on the task of w, by place and never by type, so
// the step after the sign-off reads the report the owner read. An issue with no plan rows walks
// today's line on today's steps (todaysWalk), where the review stands before accepting.
func acceptedRoleOn(issue record.Issue, w Walk) (claim.Role, error) {
	place, ok := w.PlaceOf(phase.Accepting)
	if !ok || place.Position < 2 {
		return "", fmt.Errorf("sign off %s: task %s of its line %v has no step before its acceptance", issue.Key, w.Task, w.Line)
	}
	return claim.Role(w.Steps[place.Position-2].Role), nil
}

// SignOffRefusal is the refusal the architect's sign_off fact meets as the daemon records its
// issue now, nil where the sign-off is taken: the fences every architect's request meets
// (requestRefusal: the tree's architect, the generation and the run of accepting the route read),
// then every refusal of signOff, read and never written, so the sign_off route judges a sign-off in a
// read-only transaction before it writes anything in Dispatch, and the fact judges it again in its
// own. It reads the task the fact names, or the one task at accepting (signOffRefusal), and judges
// the sign-off on that task's scope, walk and pull-request row (scopePullRequestRow), as signOff
// moves it. accepts says whether the sign-off accepts the issue (signOffAccepts): only such a
// sign-off writes retro in Dispatch ahead of its fact, and one its plan moves to a later step writes
// nothing ahead, since its transition's status row writes that step's status. An issue the daemon
// does not record is refused nothing and answers accepts, for the fact's handler to decide.
func (e *Engine) SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (refusal *intake.Refusal, accepts bool, err error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return nil, err == nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, false, err
	}
	s, refusal, err := e.signOffRefusal(ctx, tx, *issue, fact.Task)
	if err != nil || refusal != nil {
		return refusal, false, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return nil, false, err
	}
	return nil, signOffAccepts(s, pr), nil
}

// signOffAccepts says whether the sign-off of s's task, the task the sign-off accepts, moves it
// into a phase that shows retro, the acceptance's status (PhaseStatus), by the row of its walk
// that transition takes from where the task stands (TaskScope.at), read with the snapshot
// transition reads it with (transitionSnapshot) and pr, that task's pull-request row the caller
// read (scopePullRequestRow). A plan can put the owner's acceptance before a tester's or a
// reviewer's step (plan's validate), and the sign-off then moves the issue to that step, which the
// daemon records as no acceptance.
func signOffAccepts(s TaskScope, pr *record.PullRequest) bool {
	at := s.at()
	row, ok := s.walk.row(at, TriggerSignOff, record.TaskPlace{}, transitionSnapshot(at, pr))
	return ok && PhaseStatus(row.To) == PhaseStatus(phase.Retro)
}

// signOffRefusal is SignOffRefusal of issue as the caller read it, and, where it refuses nothing,
// the scope of the task the sign-off accepts: task, the one the fact names, or, where it names
// none, the one task that stands at accepting (actScope, which refuses TASK_REQUIRED where two or
// more do, and TASK_NOT_AT_PHASE for a named task elsewhere or any task of a run with no plan
// rows).
func (e *Engine) signOffRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	s, ok, refusal, err := e.actScope(ctx, tx, issue, task, phase.Accepting)
	if err != nil || refusal != nil {
		return TaskScope{}, refusal, err
	}
	if !ok {
		return TaskScope{}, refused("SIGNOFF_OUTSIDE_ACCEPTING", fmt.Sprintf("%s is in phase %s, not accepting; this sign-off changed nothing", issue.Key, issue.Phase)).Refusal, nil
	}
	return s, nil, nil
}
