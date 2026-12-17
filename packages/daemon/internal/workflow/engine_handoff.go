package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// leftItsPhase says whether role's completion of a phase s's task has already left is recorded
// rather than refused. ranUnreported decides whether this run still owes its report.
// The daemon may have moved the task on without this completion, such as on a review event.
// Its handoff gives the next phase findings a refusal would lose. Five completions remain refused:
// one from a role whose handoff already stands, which reports a phase it finished a second time;
// one from a role the daemon never started on this issue, which has held no phase to report;
// any while no role works the phase s's task stands at - on the backlog, closed, held or waiting
// on its children - which is past recording work at all; any while it stands at admitted; and one
// of a phase whose entry was raised before the issue last moved into awaiting_children
// (record.Issue.ChildrenWaitedAt), which outlives the wait: the wait stopped that phase, and the
// return starts the work again on an entry of its own (dispatch://INFRA-3320 R10; ranUnreported
// reads it). Admitted is the architect's own phase, which completes nothing (handoff), and it comes
// before every phase a worker works, so no worker's phase there is one the task moved on from:
// the guard keeps the refusal a completion at admitted had while no role was named for that
// phase. The two holds of an owner's plan are read where their task stands (TaskScope.standsAt),
// so each report of a run an event ended before the hold is taken as it is without the hold. A
// parent held for its children stands at its retro: the pass of its last step moved it there in
// place of the retro, as an approval moves an issue into accepting, so the report of the run that
// pass ended is taken as it is there. A task its owner stopped stands at the step the stop ended:
// the report of a run that left that phase earlier - a review the review event moved back to
// implementing before the stop - is taken as it is there, and the report of the role that works
// the phase it stands at is none of a phase that role has left, so it is answered as the run the
// stop ended (pastReportOf). A task with plan rows takes it the same way, whatever step it stands
// at now; the test of the run itself is ranUnreported, on row, role's row where the task stands as
// the caller read it in this transaction.
//
// Verifying is a phase no role works, so a completion there is refused like any other, but for one:
// the merger's completion of the generation that merged, while the record still owes it
// (Issue.MergerCompletionOwed). The merger completes in the turn that merged, and the merge can
// land first, so its completion is of the merge it left (the phase of its run, reportedRun),
// recorded on its own row and on the generation it worked, and refused neither
// HANDOFF_NOT_CURRENT_PHASE nor HANDOFF_STALE_GENERATION (D7). A next change waits for it
// (changeDue).
func (e *Engine) leftItsPhase(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, entry record.Run, role claim.Role, token claim.Token) (bool, error) {
	issue := s.issue
	at := s.at()
	if s.heldFor(record.HoldForChildren) || s.heldFor(record.HoldTaskStopped) {
		at = s.standsAt()
	}
	if role == claim.RoleMerger && at == phase.Verifying && issue.MergerCompletionOwed {
		return e.ranUnreported(issue, row, entry, token), nil
	}
	if at == phase.Admitted || !leavesAPhase(role) {
		return false, nil
	}
	// No role works a phase no step runs at, and a role that works one there, the step its stopped
	// task stood at among them (workingRoles), has left no phase.
	works, err := workingRoles(ctx, e.store, tx, s, at)
	if err != nil || len(works) == 0 || slices.Contains(works, role) {
		return false, err
	}
	return e.ranUnreported(issue, row, entry, token), nil
}

// leavesAPhase says whether role works a step of a task's line and so can leave one: Legion's own
// roles of a step (the planner, the implementer, the tester, the reviewer) and the merger, and a
// role the deployment defines (claim.IsDeploymentRole). The architect accepts with sign_off and
// completes nothing, and a name that is no role works nothing.
func leavesAPhase(role claim.Role) bool {
	switch role {
	case claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger:
		return true
	}
	return claim.IsDeploymentRole(role)
}

// reportedRun resolves the completion's own run before consulting the claim's newer work.
// Facts with no entry, or no stored run at that entry, keep RunOfClaim's discovery fallback.
// The run's stored role determines its phase even if its plan has changed since its start.
func (e *Engine) reportedRun(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete) (phase.Phase, record.StepRef, error) {
	var run record.Run
	var ran bool
	var err error
	if token := factClaim(s.issue, fact.Role, fact.Claim); token != "" {
		if fact.Entry > 0 {
			run, ran, err = e.store.RunOfEntry(ctx, tx, s.issue.Key, s.issue.Generation, token, fact.Role, fact.Entry)
			if err != nil {
				return "", run.Ref, err
			}
		}
		if !ran {
			run, ran, err = e.store.RunOfClaim(ctx, tx, s.issue.Key, s.issue.Generation, token)
			if err != nil {
				return "", run.Ref, err
			}
		}
		if ran {
			if at, known := run.Phase(); known {
				return at, run.Ref, nil
			}
		}
	}
	return s.at(), run.Ref, nil
}

// ranUnreported says whether the role of row, its row where issue's task stands, started its step
// in this run and has not reported it, entry being the run of the role's entry there (entryRunIn).
// The entry's task is the durable start: enter writes it on the run with the entry, generation
// clears remove it, and a carried run keeps it (record.RunEntry.Task). The entry alone survives a
// clear, and a claim can exist only for a production check's look. Neither proves a started step.
// A completion without a token reports no run. The first late report is recorded by leftItsPhase,
// or refused and spent by lateReport when the task's stop ended that started step.
func (e *Engine) ranUnreported(issue record.Issue, row record.PhaseRow, entry record.Run, token claim.Token) bool {
	if token == "" || row.Completed() {
		return false
	}
	if issue.ChildrenWaitedAt != nil && entry.StartedAt.Before(*issue.ChildrenWaitedAt) {
		return false
	}
	return entry.Entry.Task != ""
}

// pastCompletion answers role's completion of reported, a phase issue no longer stands in, in one
// of three ways: now, the refusal handoff answers at once, where the completion is of no run it
// records or refuses as late (NotCurrentPhase); late, the refusal handoff answers after the
// lingering tree's, for a task with plan rows whose stop ended the step's run (lateReport); or
// neither, where handoff records the completion of a run the daemon moved the issue on from
// without it (leftPhaseReported), on its own row, moving nothing, with or without plan rows. row is
// the role's row where s's task stands, as the caller read it in this transaction, which nothing
// has written since.
func (e *Engine) pastCompletion(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, entry record.Run, fact intake.HandoffComplete, reported phase.Phase) (now, late *intake.Refusal, err error) {
	issue := s.issue
	past, err := e.pastReportOf(ctx, tx, s, row, entry, fact, reported)
	if err != nil {
		return nil, nil, err
	}
	late = e.lateReport(s, row, entry, fact, reported, past)
	if past != leftPhaseReported && late == nil {
		return intake.NotCurrentPhase(fact.Role, s.at(), issue.Key), nil, nil
	}
	return nil, late, nil
}

// returnToOf is the place of the earlier step a failed step's report names as the one its task
// returns to (fact.ReturnTo), the zero place where it names none, or the refusal of the step it
// names (returnStep), judged on s's walk, the task whose step reports: the place of that step on
// the walk's line, by its position. It is judged against the reporting role's own step for a
// current later member of a join or a role that has left its step (Walk.placeOfRole). Every other
// current completion is judged where the task stands. A role with no step of the task names no
// place, which returnStep refuses. It is judged before
// anything is written, so a refusal moves nothing and leaves the handoff record the report names
// unused (record.PhaseRow.LastHandoff), and the agent reports again naming it. The workflow keeps
// the refusal under the report's key (intake.ApplyFact): the same report again is answered
// HANDOFF_ALREADY_RECORDED, and a report naming another step or none is a new key. A deployment
// role's fail uses the target at once, and so does the fail of a tester whose test record carries
// no check states serial; any other tester names it with no verdict, and the testing move reads it
// again only if the check states fail the tester's step (namedReturn).
func (e *Engine) returnToOf(s TaskScope, fact intake.HandoffComplete, reported phase.Phase, current bool) (record.TaskPlace, *intake.Refusal) {
	if fact.ReturnTo <= 0 {
		return record.TaskPlace{}, nil
	}
	issue, w := s.issue, s.walk
	site := standingIn(reported)
	if joined := w.joinedPlace(fact.Role); current && joined > 0 {
		site = placeNamed(record.TaskPlace{Kind: record.PlaceStep, Position: joined}, reported)
	} else if !current || reported != s.at() {
		place, _ := w.placeOfRole(fact.Role)
		site = placeNamed(place, reported)
	}
	target, refusal := returnStep(issue, w, site, fact.ReturnTo, completionReport)
	if refusal == nil {
		return target, nil
	}
	return record.TaskPlace{}, refused("RETURN_REFUSED", refusal.message()).Refusal
}

// recordStepReview keeps this run's reviewed head on its task's step row. The run's entry must
// still hold its task, so a completion read before a generation clear cannot restore its head.
func (e *Engine) recordStepReview(ctx context.Context, tx pgx.Tx, s TaskScope, row *record.PhaseRow, run record.Run, fact intake.HandoffComplete) error {
	if run.Role != fact.Role || plan.Type(run.Kept.Type) != plan.TypeReview || run.Ref.Kind() != record.PlaceStep ||
		row.StepTask != run.Ref.Task().String() || row.StepPlace != run.Ref.Position() {
		return nil
	}
	holdsTask := run.Entry.Task != ""
	if e.keepsOneCommit(s.walk, fact.Role) {
		if fact.Commit == "" || !holdsTask || fact.Entry != run.Entry.Entry {
			return nil
		}
		row.ReviewedHead = fact.Commit
		return e.store.PutPhase(ctx, tx, *row)
	}
	if why := stepCommitStays(fact, run.Entry.Entry, holdsTask); why != "" {
		e.logOnCommit(ctx, stepCommitStaysLog+why, "issue", fact.Issue, "role", fact.Role, "task", run.Ref.Task().String(),
			"step", run.Ref.Position(), "commit", fact.Commit, "completion_entry", fact.Entry, "entry", run.Entry.Entry)
		return nil
	}
	if err := recordReview(ctx, tx, e.store, s.issue, row, run, fact.Commit); err != nil {
		return err
	}
	return e.store.PutPhase(ctx, tx, *row)
}

// stepCommitStaysLog begins the line recordStepReview logs for a completion of a review step of a
// role of the plan that moves no reviewed commit, followed by its reason (stepCommitStays).
const stepCommitStaysLog = "workflow: a review step's completion moves no reviewed commit: "

// stepCommitStays is why fact, a completion of a step of the type review whose role the issue's
// plan defines, leaves the commit the step's phases row holds for its agent where it stands
// (recordStepReview), and "" where fact moves it to the commit it names (recordReview). The
// completion must name its commit as a head is spelled (reviewround.IsHead), as a review footer's
// head of another spelling names no commit, and it must be of the entry that stands: the selected
// run holds the task of that entry (holdsTask, which a generation clear empties) and its entry is
// the entry the completion carries (fact.Entry). A completion of entry 0 moves none.
func stepCommitStays(fact intake.HandoffComplete, entry int64, holdsTask bool) string {
	switch {
	case !reviewround.IsHead(fact.Commit):
		return "its commit is not spelled as a head is"
	case !holdsTask:
		return "the step's row holds no entry's task"
	case fact.Entry != entry:
		return fmt.Sprintf("it completes entry %d and the step's row stands at entry %d", fact.Entry, entry)
	}
	return ""
}

func (e *Engine) handoff(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) (result intake.Result, err error) {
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
	// The architect is the role of accepting, which accepts with sign_off: no completion of its own
	// moves an issue, so an architect's is refused before the phase gate would pass it.
	if fact.Role == claim.RoleArchitect {
		return refused("ACCEPTANCE_IS_SIGN_OFF", fmt.Sprintf("the architect accepts %s with sign_off, not handoff_complete; this completion changed nothing", issue.Key)), nil
	}
	// A completion is of one task's step (completionScope), whatever the plan's count of tasks:
	// the rest of this handler reads where that task stands (TaskScope.standing) and moves that
	// task alone. A completion of the role's own claim that reaches no step of the plan is read on
	// the plan's task that merges, whose step the refusals below judge; a keyed agent's claim that
	// reaches none is of no step, and is refused NoStepOfPlan here.
	s, ok, err := e.completionScope(ctx, tx, *issue, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if !ok {
		return intake.Result{Refusal: intake.NoStepOfPlan(fact.Role, issue.Key)}, nil
	}
	view := s.issue
	issue = &view
	at := s.at()
	if s.walk.State == record.TaskPassed {
		return refused("HANDOFF_NOT_CURRENT_PHASE", fmt.Sprintf("Task %s of %s passed its own steps and waits for attestation. This completion changed nothing.", s.walk.Task, issue.Key)), nil
	}
	// The route judged the entry this completion is of on its own read of the role's row, before
	// this lock (api's answerCompletion). An entry raised between that read and this transaction —
	// a move back and the phase entered again, a re-admission's promotion, or a fix's start — would
	// otherwise take the old turn's report as the new entry's: the transition below acts on the row
	// as it stands now, a step, a retro and a merge end with no record that says which entry's work
	// a completion is (HANDOFF_NOT_NEW holds only the phases with one), a completion of a phase the
	// role has left since would be recorded on the row over the run it stands on (leftItsPhase),
	// and one of a task stopped since would be refused as late with its record written as the row's
	// last one (spendLateHandoff). So the route's one rule (intake.CompletionFence) is judged again
	// here, after the generation's and the architect's refusals, before any answer that writes, on
	// the run, the pull request and the task's current running fix this transaction reads. A
	// completion level with its run is none of the rule's (record.EntriesDiffer), and goes on as
	// before.
	//
	// Its refusal is left unspent, as the route's writes nothing under the completion's key, so a
	// later call under that key is judged by the fence again. The row read here, on the walk of the
	// completion's scope (completionScope), is the one pastCompletion reads below, and that scope is
	// the one pastCompletion and returnToOf read, since nothing is written before them.
	row, err := e.phaseRowOn(ctx, tx, *issue, s.walk, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	entry, err := e.entryRunOn(ctx, tx, *issue, s.walk, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	// Two claims of one issue can hold one role, and the step's worker is one of them: the claim of
	// the run whose start raised the entry the role stands on there, and for a step no run of which
	// has started the claim its start will run it on (entryWorker). A completion from the other is
	// no report of the step: taken, it would move the issue, and every later start and message of
	// the step would reach the claim the run names, not the one that reported. It is refused before
	// this transaction writes anything (intake.StepWorkerFence says what the route can have recorded
	// by then), and left unspent, so the same report applies should a later entry of the step give
	// it to that claim. A row that runs no step of the plan names no worker, and a completion that
	// names no claim, from a route before the claim was carried, is judged by its role as before.
	if row.StepTask != "" {
		worker, err := entryWorker(s, fact.Role, entry)
		if err != nil {
			return intake.Result{}, err
		}
		if refusal := intake.StepWorkerFence(issue.Key, fact.Role, fact.Claim, worker); refusal != nil {
			return intake.Result{Refusal: refusal, Unspent: true}, nil
		}
	}
	// Read the task's current running fix even when the route named none: a fix can start after
	// an ordinary completion passed the route, or a later fix can raise the entry after the named
	// fix ended. The named-fix check below must not hide the current entry's refusal.
	var runningFix *record.TaskFix
	if fact.Role == claim.RoleImplementer {
		if runningFix, err = record.RunningFixOf(ctx, tx, e.store, issue, s.walk.Task); err != nil {
			return intake.Result{}, err
		}
	}
	if refusal := intake.CompletionFence(*issue, at, fact.Role, fact.Entry, entry.Entry, runningFix, fact.Commit, pr, nil); refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: true}, nil
	}
	// A role can still be mid-turn in a phase the issue has left: the review event moves reviewing
	// on, so a reviewer's own request for changes starts the implementer before the reviewer's
	// handoff lands. Its completion is recorded on its own row and moves nothing (leftItsPhase),
	// and the handoff it names is the report of the run of its step the move ended
	// (reportEndedStep).
	//
	// reported is the phase this completion is of: the phase of the run its claim runs or last ran
	// (reportedRun), which is the task's own where the run is open there and,
	// for a run the task has moved on without, the phase of that run's place, which pastCompletion
	// answers. At step, a completion is current only from the role of the running step
	// (TaskScope.stepIsOf). At a join (Walk.joins), whose steps run together at the phase of its
	// first step, it is current from the claim of each step of the join whose report the join has
	// not taken, the running step of the task the completion's claim runs
	// (TaskScope.stepOfClaimAgent of factAgent) being of its role at the phase the task stands at,
	// and it reports the phase of that role's own step: the reviewer of tester+reviewer reports
	// reviewing while the task stands in testing, and the tester's second report of one run is none
	// of a step that runs.
	reported, ref, err := e.reportedRun(ctx, tx, s, fact)
	if err != nil {
		return intake.Result{}, err
	}
	current := reported == at && s.stepIsOf(fact.Role)
	joined := s.walk.joins() && at == s.walk.placePhase()
	if joined {
		running, err := e.running(ctx, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
		step, ok := s.stepOfClaimAgent(running, factAgent(fact.Role, fact.Claim))
		own := s.walk.joinedPlace(fact.Role)
		place := step.At
		if place == (record.TaskPlace{}) {
			place = step.Place
		}
		current = ok && own > 0 && step.Role == fact.Role && step.Place == s.walk.Place &&
			place == (record.TaskPlace{Kind: record.PlaceStep, Position: own}) &&
			(ref == (record.StepRef{}) || ref == entry.Ref)
		// A reviewer can finish its original rejection report after the join returned the
		// failed input and waits for attestation. It is no longer in Running, so use the
		// exact original run and the late-report fence instead of treating it as a new step.
		if !current && own > 0 && ref != (record.StepRef{}) && ref == entry.Ref &&
			intake.LateAttestationReport(s.plan, s.walk.Task, own, row, entry, fact.Commit) {
			current = true
		}
		if current {
			reported = s.walk.steps()[own-1]
		}
	}
	var fixing *record.TaskFix
	var fixWalk Walk
	// A fix's completion (fact.Fix) is of the step the fix runs again, of phase implementing,
	// whatever phase the task stands in: it ends the fix (fixCompleted), not the step of the task's
	// phase, and a completion of a fix that runs no more is refused before anything is written
	// (runningFixOf).
	if fact.Fix > 0 {
		var refusal *intake.Refusal
		if fixWalk, fixing, refusal, err = e.runningFixOf(ctx, tx, *issue, fact.Fix); err != nil || refusal != nil {
			return intake.Result{Refusal: refusal}, err
		}
		reported, current = phase.Implementing, false
	}
	var late *intake.Refusal
	if !current && fixing == nil {
		var now *intake.Refusal
		if now, late, err = e.pastCompletion(ctx, tx, s, row, entry, fact, reported); err != nil || now != nil {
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
	// since a landed merge forward asks the reviewer for no new review. The fence is judged for the
	// task of the completion's scope, whose fix may have taken a merge forward as its own
	// (mergedForwardRefusal, fixOwns).
	if current {
		refusal, fenced, err := e.mergedForwardRefusalOf(ctx, tx, s, fact.Role, reported, fact.Commit, pr)
		if err != nil {
			return intake.Result{}, err
		}
		if fenced {
			return refusal.Result(), nil
		}
	}
	reportingPlace := s.of(fact.Role).walk.Place.Position
	lateAttestation := current && intake.LateAttestationReport(s.plan, s.walk.Task, reportingPlace, row, entry, fact.Commit)
	correctedAttestation := current && intake.CorrectedAttestationReport(s.plan, s.walk.Task, reportingPlace, row, fact)
	attestations, attestationRefusal := completionAttestations(s, row, entry, fact, current)
	if attestationRefusal != nil {
		return intake.Result{Refusal: attestationRefusal, Unspent: true}, nil
	}
	if word, _, ok := phase.Handoff(reported); ok {
		// A phase with a handoff ends with a Dispatch handoff record, which the route read back
		// and held to this issue, the phase's word, the reported version and the claim's session:
		// the record the role named for its previous phase means this phase wrote none.
		if fact.HandoffRecord == "" {
			return refused("HANDOFF_RECORD_REQUIRED", fmt.Sprintf("the %s's completion of phase %s of %s names no handoff record: write it with `dispatch handoff-write --issue %s --phase %s --body-file <file>`, then complete again; this completion changed nothing",
				fact.Role, reported, issue.Key, issue.Key, word)), nil
		}
		if fact.HandoffRecord == row.LastHandoff && !correctedAttestation {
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
	if refusal := planRatingRefusal(fact, current && at == phase.Retro, reported); refusal != nil {
		return intake.Result{Refusal: refusal, Unspent: true}, nil
	}
	// The round as the completion found it, weighed by the rule settleRound weighs the round by
	// (weighRound), is what a notice is deduped against (settleRound): a round already stuck at
	// this head before the completion was told then, and the completion adds nothing to it; a round
	// the completion itself leaves stuck - one it completed with no decision, or with an approval of
	// other code - was not stuck before it, and is told. The round judges its task's own pull
	// request and, for the task that works the issue's links, each open linked pull request that is
	// not a draft on GitHub (reviewRound).
	pulls, err := e.roundPullsOn(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	found, err := e.weighRound(ctx, tx, s, row, pulls)
	if err != nil {
		return intake.Result{}, err
	}
	if row.ReviewedHead != "" && len(row.Reviews) == 0 && !e.keepsOneCommit(s.walk, fact.Role) {
		prepared, err := reviewHistoryRow(ctx, tx, e.store, *issue, s.walk.Task, row, []record.Run{entry})
		if err != nil {
			return intake.Result{}, err
		}
		row.Reviews = prepared.Reviews
	}
	// A tester whose test record carries a check states serial gives no verdict: the states at the
	// head it tested decide its step (decideTesting). Where it carries none, Dispatch published no
	// state of that head and its verdict decides instead (verdictMove), so the row keeps it, as it
	// keeps the verdict of a role the deployment or the plan defines. The inputs a tester names
	// failed are kept on its row and read when its step is decided (testerAttestations).
	row.Claim, row.HandoffCommit, row.Summary, row.CompletedAt = fact.Claim, fact.Commit, fact.Summary, e.now()
	row.HandoffRecord, row.HandoffVersion, row.StatesSerial, row.ReturnTo = fact.HandoffRecord, fact.HandoffVersion, fact.StatesSerial, fact.ReturnTo
	if claim.IsDeploymentRole(fact.Role) || fact.Role == claim.RoleTester && fact.StatesSerial == nil {
		row.Verdict = fact.Verdict
	}
	if fact.Role == claim.RoleTester {
		row.FailedTasks = slices.Clone(fact.FailedTasks)
	}
	if current && e.technicalReviewReadOwed(s, row, pr) {
		decision := reviewDecisionCopy(row.Decision)
		decision.DeferredStuck = &record.DeferredReviewStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA,
			HandoffRecord: row.HandoffRecord, HandoffVersion: row.HandoffVersion}
		row.Decision = &decision
	}
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return intake.Result{}, err
	}
	if current && s.walk.TaskAttestations {
		if err := e.keepCompletionAttestations(ctx, tx, s, fact, attestations); err != nil {
			return intake.Result{}, err
		}
		if s.plan, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return intake.Result{}, err
		}
	}
	// Two of the six movements are this one write (the rule in dispatchIssue): the handoff the
	// role recorded, and the completion that reports it. Every refusal above returned before it,
	// so a completion that changed nothing marks nothing, and the completions that move the issue
	// no further than this row — a tester whose move waits for check states, an implementer whose
	// pull request has not been recorded yet, a role reporting a phase the issue has already left —
	// are movements all the same, which is why the mark is here and not only in the transitions
	// below.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	if fixing != nil {
		return intake.Result{}, e.fixCompleted(ctx, tx, *issue, fixWalk, fixing, fact, pr)
	}
	if !current {
		if err := e.reportEndedStep(ctx, tx, s, ref, fact.HandoffRecord); err != nil {
			return intake.Result{}, err
		}
		// The merger's completion of the merged generation, taken in verifying (leftItsPhase),
		// is the moment a next change waits for (mergerCompleted). It is read on the task the
		// completion is of, the task that merges, which stands in verifying while its issue's close
		// waits (record.StandingOfTask). Its receipt is kept in this transaction
		// (record.MarkMergerCompletion), so it commits with the completion and rolls back with
		// it. Only this completion keeps one: a merger's completion taken in merging keeps none.
		// The completion route reads the receipt to answer the same completion sent again from a
		// claim that serves no run, after the claim's task was dropped or the next change cleared
		// the row (api's recordedMergerCompletion). The entry it keeps is the one the merger's run
		// raised (entryRunOn), the record of a worker's entry, never the frozen phases row's.
		if fact.Role == claim.RoleMerger && at == phase.Verifying && issue.MergerCompletionOwed {
			if err := record.MarkMergerCompletion(ctx, e.store, tx, issue.Key, row.Claim, row.HandoffCommit, issue.Generation, entry.Entry.Entry); err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.mergerCompleted(ctx, tx, issue.Key)
		}
		return intake.Result{}, nil
	}
	if lateAttestation {
		return intake.Result{}, e.deliverLateAttestationReport(ctx, tx, s, row, ref)
	}
	// Only this task's transition can name the completion's next workers: one, or each step of a
	// join it starts. The scope ends before the fact's settlers run, which may start other work the
	// completion merely made ready.
	started := completionStart{issue: issue.Key, task: s.walk.Task}
	ctx = context.WithValue(ctx, completionStartKey{}, &started)
	defer func() {
		if err == nil && result.Refusal == nil {
			result.Started = started.roles
		}
	}()
	// A current completion is of the phase it reports (reported): the phase the task stands at, or
	// at a join the phase of the completing role's own step.
	switch reported {
	case phase.Planning:
		return intake.Result{}, e.transition(ctx, tx, s, TriggerPlannerCompleted, record.TaskPlace{}, row, pr, moveWhy{})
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
			return intake.Result{}, e.tellPullRequestAtAnotherHead(ctx, tx, s, row, *pr)
		}
		return intake.Result{}, e.implementationReady(ctx, tx, s, row, pr)
	case phase.Testing:
		// A test record that carries a check states serial is decided by the states Dispatch
		// published at the tested head, once the daemon holds them through that serial, and one that
		// carries none by the tester's verdict (verdictMove). Outside a join a fail returns the work
		// to the step the completion named (row.ReturnTo), or, where it named none, as every failed
		// step that names none does: to the first implementation step
		// before it in the walk's task (transition's returnOf), or to implementing for a run with no
		// plan rows. At a join the decision is the tester's report of its step (reportJoined), and
		// the join moves once each of its steps has reported. The step named was judged above
		// (returnToOf).
		return intake.Result{}, e.decideTesting(ctx, tx, s, row, pr, atTesterCompletion)
	case phase.Reviewing:
		// The end of the round settles a join's review step as its report (settleReview).
		_, err := e.settleRound(ctx, tx, s, row, pulls, found, byCompletion)
		return intake.Result{}, err
	case phase.Step:
		// A role the deployment or the plan defines reports pass or fail and writes no handoff
		// record, and moves on its own report, never on check states; its fail goes back to the step
		// its returnTo names, or to the one its plan reads (returnOf). A custom review records its
		// head before the move can raise another agent's entry (recordStepReview).
		if err := e.recordStepReview(ctx, tx, s, &row, entry, fact); err != nil {
			return intake.Result{}, err
		}
		switch fact.Verdict {
		case "fail":
			return intake.Result{}, e.transition(ctx, tx, s, TriggerStepFailed, returnTo, row, pr, moveWhy{})
		case "pass":
			return intake.Result{}, e.transition(ctx, tx, s, TriggerStepPassed, record.TaskPlace{}, row, pr, moveWhy{})
		}
	case phase.Retro:
		// The completion that ends the retro carries the rating its agent gave the plan, which
		// planRatingRefusal above took on no other completion, and a plugin before the rating
		// sends none, so its retro writes no rating.
		if err := e.transition(ctx, tx, s, TriggerRetroCompleted, record.TaskPlace{}, row, pr, moveWhy{}); err != nil || fact.PlanRating == nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.rateRetro(ctx, tx, s, *fact.PlanRating)
	}
	return intake.Result{}, nil
}
