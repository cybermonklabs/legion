package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// leftItsPhase says whether role's completion of a phase its issue has already left is recorded
// rather than refused. ranUnreported decides whether this run still owes its report.
// The daemon may have moved the issue on without this completion, such as on a review event.
// Its handoff gives the next phase findings a refusal would lose. Five completions remain refused:
// one from a role whose handoff already stands, which reports a phase it finished a second time;
// one from a role the daemon never started on this issue, which has held no phase to report;
// any while no role works the issue's phase - on the backlog, closed, held or waiting on its
// children - which is past recording work at all; any while it stands at admitted; and one of a
// phase whose entry was raised before the issue last moved into awaiting_children
// (record.Issue.ChildrenWaitedAt), which outlives the wait: the wait stopped that phase, and the
// return starts the work again on an entry of its own (dispatch://INFRA-3320 R10; ranUnreported
// reads it). Admitted is the architect's own phase (phase.RoleFor), which completes nothing
// (handoff), and it comes before every phase a worker works, so no worker's phase there is one the
// issue moved on from: the guard keeps the refusal a completion at admitted had while no role was
// named for that phase. The two holds of an owner's plan are read where their
// issue stands (record.StandsAt), so each report of a run an event ended before the hold is taken
// as it is without the hold. A parent held for its children stands at its retro: the pass of its
// last step moved it there in place of the retro, as an approval moves an issue into accepting, so
// the report of the run that pass ended is taken as it is there. A task its owner stopped stands at
// the step the stop ended: the report of a run that left that phase earlier - a review the review
// event moved back to implementing before the stop - is taken as it is there, and the report of the
// role that works the phase it stands at is none of a phase that role has left, so it is answered
// as the run the stop ended (pastReportOf). A task with plan rows takes it the same way, whatever
// step it stands at now; the test of the run itself is ranUnreported, on row, role's row where the
// task stands as the caller read it in this transaction.
//
// Verifying is a phase no role works, so a completion there is refused like any other, but for one:
// the merger's completion of the generation that merged, while the record still owes it
// (Issue.MergerCompletionOwed). The merger completes in the turn that merged, and the merge can
// land first, so its completion is of the merge it left (phase.LeftBy answers merging), recorded on
// its own row and on the generation it worked, and refused neither HANDOFF_NOT_CURRENT_PHASE nor
// HANDOFF_STALE_GENERATION (D7). A next change waits for it (changeDue).
func (e *Engine) leftItsPhase(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.PhaseRow, role claim.Role, token claim.Token) (bool, error) {
	at := issue.Phase
	if record.HeldForChildren(issue) || record.HeldFor(issue, record.HoldTaskStopped) {
		at = record.StandsAt(issue)
	}
	if role == claim.RoleMerger && at == phase.Verifying && issue.MergerCompletionOwed {
		return e.ranUnreported(issue, row, token), nil
	}
	if at == phase.Admitted || phase.LeftBy(role, at) == "" {
		return false, nil
	}
	// No role works a phase no step runs at, and a role that works one there, the step its stopped
	// task stood at among them (record.WorkingRoles), has left no phase.
	works, err := record.WorkingRoles(ctx, e.store, tx, issue, at)
	if err != nil || len(works) == 0 || slices.Contains(works, role) {
		return false, err
	}
	return e.ranUnreported(issue, row, token), nil
}

// ranUnreported says whether the role of row, its row where issue's task stands, started its step
// in this run and has not reported it.
// EntryTask is the durable start: enter writes it with the entry, generation clears remove it,
// and a carried run keeps it. Entry alone survives a clear, and a claim can exist only for a
// production check's look. Neither proves a started step. A completion without a token reports
// no run. The first late report is recorded by leftItsPhase, or refused and spent by lateReport
// when the task's stop ended that started step.
func (e *Engine) ranUnreported(issue record.Issue, row record.PhaseRow, token claim.Token) bool {
	if token == "" || row.Completed() {
		return false
	}
	if issue.ChildrenWaitedAt != nil && row.EntryRaisedAt.Before(*issue.ChildrenWaitedAt) {
		return false
	}
	return row.EntryTask != ""
}

// pastCompletion answers role's completion of reported, a phase issue no longer stands in, in one
// of three ways: now, the refusal handoff answers at once, where the completion is of no run it
// records or refuses as late (NotCurrentPhase); late, the refusal handoff answers after the
// lingering tree's, for a task with plan rows whose stop ended the step's run (lateReport); or
// neither, where handoff records the completion of a run the daemon moved the issue on from
// without it (leftPhaseReported), on its own row, moving nothing, with or without plan rows. row is
// the role's row where s's task stands, as the caller read it in this transaction, which nothing
// has written since.
func (e *Engine) pastCompletion(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, fact intake.HandoffComplete, reported phase.Phase) (now, late *intake.Refusal, err error) {
	issue := s.issue
	past, err := e.pastReportOf(ctx, tx, s, row, fact, reported)
	if err != nil {
		return nil, nil, err
	}
	late = e.lateReport(s, row, fact, reported, past)
	if past != leftPhaseReported && late == nil {
		return intake.NotCurrentPhase(fact.Role, issue.Phase, issue.Key), nil, nil
	}
	return nil, late, nil
}

// returnToOf is the place of the earlier step a failed step's report names as the one its task
// returns to (fact.ReturnTo), the zero place where it names none, or the refusal of the step it
// names (returnStep), judged on s's walk, the task whose step reports: the place of that step on
// the walk's line, by its position. It is judged against the place of the step that reports: where
// the task stands for a current completion, and the place of the role's own step for a role that
// has left it (Walk.placeOfRole), so of two steps that run as step, the reporting role's own; a
// role with no step of the task names no place, which returnStep refuses. It is judged before
// anything is written, so a refusal moves nothing and leaves the handoff record the report names
// unused (record.PhaseRow.LastHandoff), and the agent reports again naming it. The workflow keeps
// the refusal under the report's key (intake.ApplyFact): the same report again is answered
// HANDOFF_ALREADY_RECORDED, and a report naming another step or none is a new key.
func (e *Engine) returnToOf(s TaskScope, fact intake.HandoffComplete, reported phase.Phase, current bool) (record.TaskPlace, *intake.Refusal) {
	if fact.ReturnTo <= 0 {
		return record.TaskPlace{}, nil
	}
	issue, w := s.issue, s.walk
	site := standingIn(reported)
	if !current {
		place, _ := w.placeOfRole(fact.Role)
		site = placeNamed(place, reported)
	}
	target, why := returnStep(issue, w, site, fact.ReturnTo)
	if why == "" {
		return target, nil
	}
	return record.TaskPlace{}, refused("RETURN_REFUSED", why).Refusal
}

func (e *Engine) handoff(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// Every completion names a run: the route reads it from the claim, or, for a claim serving
	// none, from the task the claim is holding when that task is of the issue's own current
	// generation and phase, and it refuses a completion it can attribute to no run, so a fact
	// reaching here always carries one.
	if fact.Generation != issue.Generation {
		return refused("HANDOFF_STALE_GENERATION", fmt.Sprintf("%s is on generation %d and this completion is generation %d's; the run it reports is over",
			issue.Key, issue.Generation, fact.Generation)), nil
	}
	// phase.RoleFor(accepting) is the architect, which accepts with sign_off: no completion of its own
	// moves an issue, so an architect's is refused before the phase gate would pass it.
	if fact.Role == claim.RoleArchitect {
		return refused("ACCEPTANCE_IS_SIGN_OFF", fmt.Sprintf("the architect accepts %s with sign_off, not handoff_complete; this completion changed nothing", issue.Key)), nil
	}
	// A completion is of one task's step (completionScope), whatever the plan's count of tasks:
	// the rest of this handler reads the copy of the issue read for that task, which stands in its
	// own phase, and moves that task alone. A completion of the role's own claim that reaches no
	// step of the plan is read on the plan's task that merges, whose step the refusals below judge;
	// a keyed agent's claim that reaches none is of no step, and is refused NoStepOfPlan here.
	s, ok, err := e.completionScope(ctx, tx, *issue, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if !ok {
		return intake.Result{Refusal: intake.NoStepOfPlan(fact.Role, issue.Key)}, nil
	}
	view := s.issue
	issue = &view
	// The route judged the entry this completion is of on its own read of the role's row, before
	// this lock (api's answerCompletion). An entry raised between that read and this transaction —
	// a move back and the phase entered again, or a re-admission's promotion — would otherwise take
	// the old turn's report as the new entry's: the transition below acts on the row as it stands
	// now, a retro and a merge end with no record that says which entry's work a completion is
	// (HANDOFF_NOT_NEW holds only the phases with one), a completion of a phase the role has left
	// since would be recorded on the row over the run it stands on (leftItsPhase), and one of a task
	// stopped since would be refused as late with its record written as the row's last one
	// (spendLateHandoff). So the route's one rule (intake.EntryFence) is judged again here, after
	// the generation's and the architect's refusals, before any answer that writes, on the row and
	// the pull request this transaction reads. A completion level with its row is none of the
	// rule's (record.EntriesDiffer), and goes on as before.
	//
	// Its refusal is left unspent, as the route's writes nothing under the completion's key, so a
	// later call under that key is judged by the fence again. The row read here, on the walk of the
	// completion's scope (completionScope), is the one pastCompletion reads below, and that scope is
	// the one pastCompletion and returnToOf read, since nothing is written before them.
	row, rowPlace, rowFound, err := e.stepRowOn(ctx, tx, *issue, s.walk, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	// Two claims of one issue can hold one role (record.WorkerClaim), and the step's worker is one
	// of them (stepWorkerOf, record.StepWorkerAt). A completion from the other is no report of
	// the step: taken, it would move the issue and write its own claim on the row, and every later
	// start and message of the step would reach it. It is refused before this transaction writes
	// anything (intake.StepWorkerFence says what the route can have recorded by then), and left
	// unspent, so the same report applies should a later entry of the step give it to that
	// claim. A row that runs no step of the plan names no worker, and a completion that names no
	// claim, from a route before the claim was carried, is judged by its role as before.
	if row.StepTask != "" {
		worker, err := stepWorkerOf(*issue, s.walk, fact.Role, row, rowPlace, rowFound)
		if err != nil {
			return intake.Result{}, err
		}
		if refusal := intake.StepWorkerFence(issue.Key, fact.Role, fact.Claim, worker); refusal != nil {
			return intake.Result{Refusal: refusal, Unspent: true}, nil
		}
	}
	if refusal := intake.EntryFence(*issue, fact.Role, fact.Entry, row.Entry, row.EntryMovedBack, fact.Commit, pr, nil); refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: true}, nil
	}
	// A role can still be mid-turn in a phase the issue has left: the review event moves reviewing
	// on, so a reviewer's own request for changes starts the implementer before the reviewer's
	// handoff lands. Its completion is recorded on its own row and moves nothing (leftItsPhase),
	// and the handoff it names is the report of the run of its step the move ended
	// (reportEndedStep).
	//
	// reported is the phase this completion is of (phase.Of): the issue's own, or, for a role the
	// issue has moved on without, the phase that role has left, which pastCompletion answers. At
	// step, a completion is current only from the role of the running step (Issue.StepIsOf).
	reported := phase.Of(fact.Role, issue.Phase)
	current := reported == issue.Phase && issue.StepIsOf(fact.Role)
	var late *intake.Refusal
	if !current {
		var now *intake.Refusal
		if now, late, err = e.pastCompletion(ctx, tx, s, row, fact, reported); err != nil || now != nil {
			return intake.Result{Refusal: now}, err
		}
	}
	// A worker still in its turn when its tree's root closed can yet complete; linger holds the
	// member where it stood (record.TreeLingers), so the completion moves nothing.
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(*issue, fmt.Sprintf("the %s's completion of phase %s", fact.Role, reported)), nil
	}
	if late != nil {
		if err := e.spendLateHandoff(ctx, tx, fact, row); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{Refusal: late}, nil
	}
	returnTo, refusal := e.returnToOf(s, fact, reported, current)
	if refusal != nil {
		return intake.Result{Refusal: refusal}, nil
	}
	// A completion of the phase the issue stands in that is at the head a merge forward replaced
	// reports code the pull request no longer stands on, and one that names no head once such a
	// merge landed says nothing about which head it judged: each is refused and moves nothing
	// (mergedForwardRefusalOf, which tells an agent the merge is its own to make where it works the
	// asked role's step too). A completion of a phase the issue has left is not
	// fenced: it moves nothing, and its handoff is the report of the work the role did before the
	// move, which the next phase reads (leftItsPhase) and no later completion can make again,
	// since a landed merge forward asks the reviewer for no new review.
	if current {
		refusal, fenced, err := e.mergedForwardRefusalOf(ctx, tx, *issue, fact.Role, reported, fact.Commit, pr)
		if err != nil {
			return intake.Result{}, err
		}
		if fenced {
			return refusal.Result(), nil
		}
	}
	if word, _, ok := phase.Handoff(reported); ok {
		// A phase with a handoff ends with a Dispatch handoff record, which the route read back
		// and held to this issue, the phase's word, the reported version and the claim's session:
		// the record the role named for its previous phase means this phase wrote none.
		if fact.HandoffRecord == "" {
			return refused("HANDOFF_RECORD_REQUIRED", fmt.Sprintf("the %s's completion of phase %s of %s names no handoff record: write it with `dispatch handoff-write --issue %s --phase %s --body-file <file>`, then complete again; this completion changed nothing",
				fact.Role, reported, issue.Key, issue.Key, word)), nil
		}
		if fact.HandoffRecord == row.LastHandoff {
			return refused("HANDOFF_NOT_NEW", fmt.Sprintf("the %s named handoff record %s for its previous phase of %s; write this phase's handoff with `dispatch handoff-write --issue %s --phase %s --body-file <file>` before completing",
				fact.Role, fact.HandoffRecord, issue.Key, issue.Key, word)), nil
		}
		row.LastHandoff = fact.HandoffRecord
	}
	// The rating of the plan is judged here (planRatingRefusal), past every refusal above, so a
	// held issue's, a stale run's or a lingering tree's completion is told that first, and before
	// anything is written. It reads the issue this transaction read under the fact's lock, which is
	// the read the retro ends on below (TriggerRetroCompleted): the route's read came before that
	// lock, and the issue can move between the two, as a retried hold does. Its refusal writes
	// nothing and leaves the fact unspent, so the same completion, corrected, applies under its key.
	if refusal := planRatingRefusal(fact, current && issue.Phase == phase.Retro, reported); refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: true}, nil
	}
	// The round as the completion found it is what a notice is deduped against (settleRound): a
	// round already stuck at this head before the completion was told then, and the completion
	// adds nothing to it; a round the completion itself leaves stuck - one it completed with no
	// decision, or with an approval of other code - was not stuck before it, and is told. The round
	// judges its task's own pull request and, for the task that works the issue's links, each open
	// linked pull request (roundPullsOn).
	pulls, err := e.roundPullsOn(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	found := e.reviewRound(*issue, row, pulls)
	row.Claim, row.HandoffCommit, row.Verdict, row.Summary, row.CompletedAt = fact.Claim, fact.Commit, fact.Verdict, fact.Summary, e.now()
	row.HandoffRecord, row.HandoffVersion = fact.HandoffRecord, fact.HandoffVersion
	if current && e.technicalReviewReadOwed(*issue, row, pr) {
		decision := reviewDecisionCopy(row.Decision)
		decision.DeferredStuck = &record.DeferredReviewStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA,
			HandoffRecord: row.HandoffRecord, HandoffVersion: row.HandoffVersion}
		row.Decision = &decision
	}
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return intake.Result{}, err
	}
	// Two of the six movements are this one write (the rule in dispatchIssue): the handoff the
	// role recorded, and the completion that reports it. Every refusal above returned before it,
	// so a completion that changed nothing marks nothing, and the completions that move the issue
	// no further than this row — a tester reporting neither verdict, an implementer whose pull
	// request has not been recorded yet, a role reporting a phase the issue has already left —
	// are movements all the same, which is why the mark is here and not only in the transitions
	// below.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	if !current {
		if err := e.reportEndedStep(ctx, tx, s, reported, fact.Role, fact.HandoffRecord); err != nil {
			return intake.Result{}, err
		}
		// The merger's completion of the merged generation, taken in verifying (leftItsPhase),
		// is the moment a next change waits for (mergerCompleted). It is read on the copy of the
		// task the completion is of, the task that merges, whose copy stands in verifying while its
		// issue does (scopeStanding). Its receipt is kept in this transaction
		// (record.MarkMergerCompletion), so it commits with the completion and rolls back with
		// it. Only this completion keeps one: a merger's completion taken in merging keeps none.
		// The completion route reads the receipt to answer the same completion sent again from a
		// claim that serves no run, after the claim's task was dropped or the next change cleared
		// the row (api's recordedMergerCompletion).
		if fact.Role == claim.RoleMerger && issue.Phase == phase.Verifying && issue.MergerCompletionOwed {
			if err := record.MarkMergerCompletion(ctx, e.store, tx, issue.Key, row.Claim, row.HandoffCommit, issue.Generation, row.Entry); err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.mergerCompleted(ctx, tx, issue.Key)
		}
		return intake.Result{}, nil
	}
	switch issue.Phase {
	case phase.Planning:
		return intake.Result{}, e.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, row, pr, "")
	case phase.Implementing:
		// A completion the route applied with GitHub unread has only the record to say where its
		// pull request stands, so a record holding that pull request open at another head than
		// the completion's commit holds the completion, as no pull request does, until a pull
		// request event brings the head to that commit (heldImplementationReady), and the
		// architect is told why it waits (tellPullRequestAtAnotherHead). A completion the route
		// read GitHub for found its pull request open at its commit, which the record's head can
		// lag, and moves on the record as it stands.
		if pr == nil {
			return intake.Result{}, nil
		}
		if fact.GitHubUnread && pr.State == record.PullRequestOpen && pr.HeadSHA != row.HandoffCommit {
			return intake.Result{}, e.tellPullRequestAtAnotherHead(ctx, tx, *issue, row, *pr)
		}
		return intake.Result{}, e.implementationReady(ctx, tx, s, row, pr)
	case phase.Testing:
		if fact.Verdict == "fail" {
			return intake.Result{}, e.transition(ctx, tx, s, TriggerTesterFailed, returnTo, row, pr, "")
		}
		if fact.Verdict == "pass" {
			return intake.Result{}, e.transition(ctx, tx, s, TriggerTesterPassed, record.TaskPlace{}, row, pr, "")
		}
	case phase.Reviewing:
		_, err := e.settleRound(ctx, tx, s, row, pulls, found, byCompletion)
		return intake.Result{}, err
	case phase.Step:
		// A role the deployment defines reports pass or fail and writes no handoff record; its fail
		// goes back to the step its returnTo names, or to the one its plan reads (returnOf).
		switch fact.Verdict {
		case "fail":
			return intake.Result{}, e.transition(ctx, tx, s, TriggerStepFailed, returnTo, row, pr, "")
		case "pass":
			return intake.Result{}, e.transition(ctx, tx, s, TriggerStepPassed, record.TaskPlace{}, row, pr, "")
		}
	case phase.Retro:
		// The completion that ends the retro carries the rating its agent gave the plan, which
		// planRatingRefusal above took on no other completion, and a plugin before the rating
		// sends none, so its retro writes no rating.
		if err := e.transition(ctx, tx, s, TriggerRetroCompleted, record.TaskPlace{}, row, pr, ""); err != nil || fact.PlanRating == nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.rateRetro(ctx, tx, s, *fact.PlanRating)
	}
	return intake.Result{}, nil
}
