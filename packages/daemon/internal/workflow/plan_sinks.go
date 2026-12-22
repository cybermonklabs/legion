package workflow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planSinksHeldLine is the log line of the beginning of the hold of an issue for its plan's
// unrecorded needs (sinksHoldBegan): a plan of two or more tasks with no needs recorded among them
// (record.NeedsUnrecorded), with no one task that merges. One line for each issue each time its
// hold begins, whichever write first derives it: at the boot, at the workflow core's load, at a
// carry, at a first step or at the move of a task. The first boot of the release that holds such
// issues counts them by it.
const planSinksHeldLine = "workflow: this release holds an issue whose plan of two or more tasks records no needs, and the workflow core steps none of its work"

// planSinksRefusedLine is the log line of each completion refused PLAN_SINKS_HELD
// (RefusedForSinks): one for each refused call, so the release counts the calls the hold refused.
const planSinksRefusedLine = "workflow: a completion of an issue held for its plan's unrecorded needs is refused, and nothing of it is recorded"

// planSinksTodoLine is the log line of a person's todo on a root held for its plan's unrecorded
// needs (releaseHeldRoot): the todo is taken, the hold stands, nothing of the root starts, and the
// version its architect registers is what ends it. One line for each such todo.
const planSinksTodoLine = "workflow: a todo on a root held for its plan's unrecorded needs keeps the hold, and starts nothing"

// sinksDeferredStartLine is the log line of each start a fact made of an issue held for its plan's
// unrecorded needs, which the workflow core refused for the hold (giveStarts): the fact is applied,
// the task's move written, and the start deferred to the version that ends the hold (endSinksHold).
const sinksDeferredStartLine = "workflow: a start of an issue held for its plan's unrecorded needs waits for the version that ends the hold"

// sinksHeldReviewLine is the log line of each review of an issue held for its plan's unrecorded
// needs that the hold keeps (keepHeldReview): the workflow core applied nothing of it, and the
// version that ends the hold gives it to the core (giveHeldReviews). One line for each review kept,
// none for the same review again.
const sinksHeldReviewLine = "workflow: a review of an issue held for its plan's unrecorded needs waits for the version that ends the hold"

// sinksLostWorkerLine is the log line of each worker lost on an issue held for its plan's
// unrecorded needs that the hold keeps (holdLostWorker): the architect is told the failure, and the
// workflow core is told it by the version that ends the hold (giveHeldLostWorkers).
const sinksLostWorkerLine = "workflow: a worker lost on an issue held for its plan's unrecorded needs waits for the version that ends the hold"

// sinksLostWorkerSource is the source of the marks (processed_events) that keep each failure of a
// worker lost on an issue held for its plan's unrecorded needs (holdLostWorker, heldLostWorkerMark).
const sinksLostWorkerSource = "sinks-held-worker-lost"

// sinksCallRefusedLine is the log line of each call of an agent refused PLAN_SINKS_HELD up front
// (sinksHeldCall): one for each refused call, naming the call, the issue and the plan's version.
const sinksCallRefusedLine = "workflow: a call of an agent on an issue held for its plan's unrecorded needs is refused, and nothing of it is recorded"

// sinksEndStartsLine is the log line of each start the version that ends the hold makes of a task
// that stood at a step with no run (endSinksHold).
const sinksEndStartsLine = "workflow: the version that ends the hold of its issue starts a task that stood at a step with no run"

// sinksHeldCall is the refusal, before any write, of an agent's call on an issue held for its
// plan's unrecorded needs (record.SinksHold): a worker's move back (BackwardMove), the
// architect's sign-off (SignOff), the implementer's retro report (RetroReport), the owner's stop
// of a task (TaskStopped), a report or withdrawal of a defect (DefectReport, DefectWithdrawal), the
// close of a root (CloseRoot), a worker's declaration of a wait (WaitDeclared) and a retry or
// escalation (RetryOrEscalate: the architect's, or the operator's `legion claims retry` of a held
// issue, which api's claim retry sends with no claim). Each moves the issue's work or records an act
// of it, and the core steps none of that work: a move would hand a start the core refuses, and the
// start would wait for the version while the caller read the call as taken. The hold is the
// issue's, not a task's, so the retry or escalation is answered here, before any held task is
// chosen: no task of such a plan needs to stand held or stopped for it. An architect's request is
// judged on the record first (Engine.apply's requestRefusal), so a caller whose generation is stale
// or who no longer owns the issue is answered that and never the hold's words; the architect's move
// back, whose generation the workflow core fences, is judged on its ownership alone there, so a
// stale one is answered the hold. So each is answered 409 PLAN_SINKS_HELD, unspent, with the hold's
// words and what its caller does, and logs one line.
// A completion's refusal tells the worker to send that completion again (workflowcore's
// Completion, record.PlanSinksHeldInstruction); these are no completion, so a worker's call is told
// to keep its work and wait (record.PlanSinksWorkerCallInstruction) and an architect's to register
// the version first (record.PlanSinksArchitectCallInstruction), each told that the call changed
// nothing and that sending it again changes nothing while the hold stands. Every other call either
// is refused on the hold where it is made (the operator's restart of a role, RestartPhase, which
// that route sends where it read the issue unheld: restartPhase; the person's todo, which keeps the
// hold: releaseHeldRoot), ends the hold (PlanGiven), or is of an issue past its merge, which the
// hold never holds (CheckReport: record.ChangeMerged). It answers nil for every other fact and an
// issue the hold does not hold. A caller that reads the issue's plan for its own judgement reads it
// once and asks sinksHeldCallOn (SignOffRefusal, CloseRootRefusal).
func (e *Engine) sinksHeldCall(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	key, _, _, ok := sinksCallOf(fact)
	if !ok {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return e.sinksHeldCallOn(ctx, fact, *issue, stored), nil
}

// sinksHeldCallOn is sinksHeldCall's refusal of fact on issue and stored, its plan in force at its
// generation, as the caller read them in its transaction: nil where fact is no call the hold
// refuses up front or the hold does not hold issue.
func (e *Engine) sinksHeldCallOn(ctx context.Context, fact intake.Fact, issue record.Issue, stored *record.StoredPlan) *intake.Refusal {
	_, call, instruction, ok := sinksCallOf(fact)
	if !ok {
		return nil
	}
	sinks, held := record.SinksHold(issue, stored)
	if !held {
		return nil
	}
	e.logOnCommit(ctx, sinksCallRefusedLine, "call", call, "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version)
	return &intake.Refusal{Status: 409, Code: record.PlanSinksHeldCode, Message: record.PlanSinksWords(issue.Key, stored, sinks) + " " +
		instruction}
}

// sinksCallOf is the issue, the call's name and what its caller is told for fact where it is a call
// the hold refuses up front (sinksHeldCall), and ok false for any other fact or a fact of no issue.
func sinksCallOf(fact intake.Fact) (key, call, instruction string, ok bool) {
	instruction = record.PlanSinksArchitectCallInstruction
	switch fact := fact.(type) {
	case intake.BackwardMove:
		key, call = fact.Issue, "phase_backward"
		if fact.Requester != claim.RoleArchitect {
			instruction = record.PlanSinksWorkerCallInstruction
		}
	case intake.SignOff:
		key, call = fact.Issue, "signoff"
	case intake.RetroReport:
		key, call, instruction = fact.Issue, "retro_report", record.PlanSinksWorkerCallInstruction
	case intake.TaskStopped:
		key, call = fact.Issue, "stop_task"
	case intake.DefectReport:
		key, call = fact.Issue, "report_defect"
	case intake.DefectWithdrawal:
		key, call = fact.Issue, "withdraw_defect"
	case intake.CloseRoot:
		key, call = fact.Issue, "close_root"
	case intake.WaitDeclared:
		key, call, instruction = fact.Run.Issue(), "wait_for", record.PlanSinksWorkerCallInstruction
	case intake.RetryOrEscalate:
		key, call = fact.Issue, "retry_or_escalate"
	default:
		return "", "", "", false
	}
	return key, call, instruction, key != ""
}

// HoldForSinks holds issue, as the record holds it in tx, for the unrecorded needs of its plan in
// force at its generation (record.SinksHold, record.HoldPlanSinks), and answers the hold's
// words (record.PlanSinksWords) and whether issue is so held. The issue is written where its rows
// put it each time (writeIssue, whose one function derives the hold: derivedStanding), so rows that
// moved past the hold leave it, and the write that first puts it in the hold begins it
// (putStanding, sinksHoldBegan); an issue held already is answered as it stands. It is the hold's
// check at the workflow core's load of an apply, which refuses to step such an issue (workflowcore's
// Load; a read of the core's state writes no hold, corerun.Reading), at the boot (holdSinksAtBoot)
// and at the first step (gateOpened). A version that leaves one such task ends it (endSinksHold).
func (e *Engine) HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", false, err
	}
	sinks, held := record.SinksHold(issue, stored)
	if !held {
		return "", false, nil
	}
	written, err := e.writeIssue(ctx, tx, issue)
	if err != nil {
		return "", false, err
	}
	// Its rows put it in verifying or at done, or give one task the merge, past where the hold
	// stands (record.SinksHold): it is left where they put it.
	if !record.HeldFor(written, record.HoldPlanSinks) {
		return "", false, nil
	}
	return record.PlanSinksWords(issue.Key, stored, sinks), true, nil
}

// sinksHoldBegan begins the hold of written for its plan's unrecorded needs, which
// the write of prior, its copy before, has just put it in (putStanding): it logs the hold's line
// once (planSinksHeldLine), naming the issue and the plan's version, dates the hold (holdBegan, out
// of prior's phase), and tells the architect, once, the hold's words with what the hold does to the
// agents' reports (record.PlanSinksNoticeWords). The architect of the tree the issue is in when the
// hold begins is the one told, as for any held notice.
func (e *Engine) sinksHoldBegan(ctx context.Context, tx pgx.Tx, prior, written record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, prior.Key, prior.Generation)
	if err != nil {
		return err
	}
	if stored == nil {
		return fmt.Errorf("begin the plan-sinks hold of %s at generation %d: it has no plan rows", prior.Key, prior.Generation)
	}
	sinks := stored.Sinks()
	e.logOnCommit(ctx, planSinksHeldLine, "issue", prior.Key, "generation", prior.Generation, "version", stored.Version.Version,
		"sinks", sinks, "from", written.Hold.From)
	if err := e.holdBegan(ctx, tx, prior.Key, prior.Phase); err != nil {
		return err
	}
	return e.notice(ctx, tx, prior.Key, record.Notice{Kind: "held", Phase: written.Hold.From,
		Reason: string(record.HoldPlanSinks), Summary: record.PlanSinksNoticeWords(record.PlanSinksWords(prior.Key, stored, sinks))})
}

// RefusedForSinks logs, once its transaction commits, the one line of a completion of issue refused
// PLAN_SINKS_HELD (planSinksRefusedLine), naming the issue and the version of the plan that holds
// it: the workflow core's load of a completion's report calls it, and no other event, so the lines
// count the refused calls.
func (e *Engine) RefusedForSinks(ctx context.Context, issue record.Issue, version record.PlanVersion) {
	e.logOnCommit(ctx, planSinksRefusedLine, "issue", issue.Key, "generation", issue.Generation, "version", version.Version)
}

// takeHeldTaskMerge takes the merge of pr, the own pull request of s's task, which stands at its
// merge in an issue held for its plan's unrecorded needs (record.SinksHold: two of its tasks
// at their merges, or one there while another has work). The hold starts no merger, but a person
// may merge the pull request on GitHub anyway: the merge is that task's alone, so its open runs end
// and it is done at its merge, and the issue is written where its rows then put it (writeIssue),
// held still where no one task merges, its held notice standing, until the version its architect
// registers (LEGION's ruling of 2026-12-20). The issue's merge, its snapshot and its close are no
// part of it: no one task's merge is the issue's while the plan holds no one task that merges.
func (e *Engine) takeHeldTaskMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) error {
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.Ref.Generation() == s.issue.Generation && run.Ref.Task() == s.walk.ID {
			if _, _, err := e.store.EndRun(ctx, tx, run.Ref, pr.HeadSHA); err != nil {
				return err
			}
		}
	}
	if err := e.store.MoveTask(ctx, tx, s.walk.ID, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone); err != nil {
		return err
	}
	issue, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil || issue == nil {
		return err
	}
	written, err := e.writeIssue(ctx, tx, *issue)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merged pull request of a task at its merge, in an issue held for its plan's unrecorded needs, moves that task alone on",
		"issue", s.issue.Key, "task", s.Task(), "pullRequest", prName(pr.Repo, pr.Number), "phase", written.Phase)
	return nil
}

// endSinksHold writes key where its rows put it once a version of its plan is written over the
// version that held it for its unrecorded needs (held, the issue as the version's judgement read
// it): every version intake takes records the needs of a plan of two or more tasks, or holds one
// task, so the version ends the hold (derivedStanding), and the line says so. An issue the version
// found held for no such plan is written by what the version starts (afterVersion), as before.
//
// It then starts what the hold deferred. While the issue was held, a fact other than an agent's
// call could move a task to a step and hand its start to the core, which refused it for the hold
// (giveStarts, sinksDeferredStartLine): the task stands running at that step, waiting for nothing,
// with no run of it open. Nothing else starts such a task: afterVersion starts the tasks that wait
// at no act whose needs are done (startReady) and hands back the starts a lost role refused
// (CoreEvents.HandBack), and the boot starts suspended claims and opens run rows, never a start
// (booted, OpenUncountedRuns). So each task the version leaves standing at a step (standingStep)
// with no open run of the issue's at that place is started here, as the step it stands at, once:
// the workflow core decides each start at the fact's settle, owing it, holding it for its agent, or
// answering nothing where it owes that start or holds it already (its guard: handedStartRefusedLine).
//
// Then it gives the workflow core each worker lost while the issue was held (giveHeldLostWorkers).
// The hold kept each such failure and told the core nothing (holdLostWorker), so the core owed no
// entry and opened no obligation for it while the hold stood; now the core counts the failure and
// owes the lost worker's entry again, and the owe's carrier sends that entry in this fact, so the
// owe's obligation opens with the start it owes. The lost worker's run stays open, so the start
// above passes over its task.
//
// Last it gives the workflow core each review the hold kept (giveHeldReviews): the core applied
// nothing of a review that arrived while the issue was held, and the record keeps no review, so the
// hold kept it (keepHeldReview), and the core now judges it as the review it is. A lost worker's
// give keeps its run, claim and entry (it owes that entry again), so a review given after it is
// judged on the same reviewer run it names, and a review that decides its round moves the task on
// after each lost worker was judged at the place it was lost at.
func (e *Engine) endSinksHold(ctx context.Context, tx pgx.Tx, held record.Issue, version int) error {
	if !record.HeldFor(held, record.HoldPlanSinks) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, held.Key)
	if err != nil || issue == nil {
		return err
	}
	written, err := e.writeIssue(ctx, tx, *issue)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a version of the plan that records its tasks' needs ends the hold of its issue",
		"issue", held.Key, "generation", held.Generation, "version", version, "phase", written.Phase)
	if err := e.startDeferredSteps(ctx, tx, written); err != nil {
		return err
	}
	if err := e.giveHeldLostWorkers(ctx, tx, written); err != nil {
		return err
	}
	return e.giveHeldReviews(ctx, tx, written)
}

// keepHeldReview keeps fact, a review of a pull request of issue that the workflow core applied
// nothing of because it holds issue for its plan's unrecorded needs (review), under key, the
// core's event key of the review as it arrived, and the entry the daemon's record of its submission
// names: a webhook of GitHub's and the review App's submission through the daemon (api's
// submitReview) apply it alike, and the record keeps the review nowhere else, so without the keep
// it is lost. The same review again, a redelivery or the webhook of a review the daemon submitted,
// is kept once (record.KeepHeldReview), and each review kept logs one line (sinksHeldReviewLine).
// The version that ends the hold gives it to the core (giveHeldReviews).
func (e *Engine) keepHeldReview(ctx context.Context, tx pgx.Tx, issue record.Issue, key string, fact intake.PullRequestReview) error {
	raw, err := json.Marshal(fact)
	if err != nil {
		return fmt.Errorf("encode the review %s of %s to keep it while the issue is held: %w", key, issue.Key, err)
	}
	entry := submission(fact).Entry
	kept, err := record.KeepHeldReview(ctx, tx, record.HeldReview{Issue: issue.Key, Generation: issue.Generation, Key: key,
		Entry: entry, Review: raw, KeptAt: e.now()})
	if err != nil || !kept {
		return err
	}
	e.logOnCommit(ctx, sinksHeldReviewLine, "issue", issue.Key, "generation", issue.Generation, "review", key, "entry", entry)
	return nil
}

// giveHeldReviews gives each review the hold kept for issue's generation (keepHeldReview), once
// the version ended the hold of issue, in the order the hold kept them, to the engine's apply of a
// fact (Engine.Apply) in the version's transaction: the path a review that arrives then takes. So
// the record supplies the daemon's submission of a review whose webhook the hold kept before the
// review route recorded it (attachSubmittedReview); the core judges each on the state the version
// left, at the pull request's head the record holds now, under the key that head gives it
// (reviewEventKey); and the review asks the read of GitHub's merge state its round owes
// (askMergeState). Each kept review is taken as it is given (record.TakeHeldReviews), so a version
// that ends a hold again gives nothing again; a redelivery of a review given here is one event
// again for the core.
func (e *Engine) giveHeldReviews(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	kept, err := record.TakeHeldReviews(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	for _, held := range kept {
		var fact intake.PullRequestReview
		if err := json.Unmarshal(held.Review, &fact); err != nil {
			return fmt.Errorf("decode the review %s the hold of %s kept: %w", held.Key, issue.Key, err)
		}
		if _, err := e.Apply(ctx, tx, fact); err != nil {
			return err
		}
	}
	return nil
}

// startDeferredSteps starts each task of issue's plan that stands running at a step, waiting for
// nothing, with no open run at that place (endSinksHold), as the step it stands at.
func (e *Engine) startDeferredSteps(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, s := range scopesOn(issue, stored) {
		if s.walk.State != record.TaskRunning || s.walk.Wait != record.StepWaitNone {
			continue
		}
		step, ok := standingStep(s)
		if !ok {
			continue
		}
		if slices.ContainsFunc(runs, func(run record.Run) bool {
			return run.Ref.Generation() == issue.Generation && run.Ref.Place() == step.place
		}) {
			continue
		}
		role := s.walk.endingRole(s.placedAt())
		e.logOnCommit(ctx, sinksEndStartsLine, "issue", issue.Key, "task", s.walk.Task, "place", placeWords(s.walk.Place), "role", role)
		if err := e.start(ctx, tx, s, role, record.WaitedStart{StepWaitFrom: s.placedAt()}, taskPull{}); err != nil {
			return err
		}
	}
	return nil
}

// holdLostWorker keeps the failure of worker, the claim of role whose step the failure is of, at
// its attempt startRow (intake.ClaimFailed.StartRow), where issue is held for its plan's unrecorded
// needs (HoldForSinks, which writes the hold where it is not written yet, as the workflow core's
// load does), and answers held: the core steps nothing of a held issue (workflowcore's Core.Load),
// so it is told nothing of the failure, owes nothing and opens no obligation while the hold stands,
// and the version that ends the hold gives it the failure (giveHeldLostWorkers). fresh says the
// hold did not keep that failure yet, and the caller tells the architect: one mark keeps each
// attempt's failure (sinksLostWorkerSource, heldLostWorkerMark), so a report again of it, a boot's
// replay among them, tells nothing again, and a failure of no attempt (startRow 0) is one of its
// own each time, as it is to the core (workerLostKey). Each failure kept logs one line
// (sinksLostWorkerLine). An issue the hold does not hold is answered held false, and nothing is
// kept.
func (e *Engine) holdLostWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, worker claim.Token,
	startRow int64,
) (held, fresh bool, err error) {
	if _, held, err = e.HoldForSinks(ctx, tx, issue); err != nil || !held {
		return false, false, err
	}
	key := workerLostKey(issue.Key, worker, startRow)
	if key == "" {
		key = fmt.Sprintf("worker_lost:%s:%s:held:%s", issue.Key, worker, rand.Text())
	}
	if fresh, err = e.store.MarkProcessed(ctx, tx, sinksLostWorkerSource, heldLostWorkerMark(issue, role, worker, key)); err != nil || !fresh {
		return true, false, err
	}
	e.logOnCommit(ctx, sinksLostWorkerLine, "issue", issue.Key, "generation", issue.Generation, "role", role, "claim", worker,
		"startRow", startRow)
	return true, true, nil
}

// heldLostWorkerMark is the mark that keeps the failure of worker, a claim of role, on issue's
// generation while issue is held for its plan's unrecorded needs (holdLostWorker), under key, the
// key the workflow core takes that failure under at the version (giveHeldLostWorkers): the issue and
// its generation, then the role and the claim, then the key last, so a key is read whole. No role
// and no claim holds a colon (claim's role grammar and agent token).
func heldLostWorkerMark(issue record.Issue, role claim.Role, worker claim.Token, key string) string {
	return fmt.Sprintf("%s:%d:%s:%s:%s", issue.Key, issue.Generation, role, worker, key)
}

// giveHeldLostWorkers gives the workflow core, once the version ended the hold of issue, each
// failure of a worker lost on issue's generation that the hold kept (holdLostWorker), as claimFailed
// gives it a failure on an issue the hold does not hold: the core judges it on the state the version
// left, counts its point and owes the lost worker's entry again where the task still runs that run
// there, and the owe's carrier sends that entry in this fact. Each failure goes under the key it was
// kept with, so the core takes it once: a version that ends a hold again, and a report again of that
// attempt from here on, are repeats. The architect was told each failure when the hold kept it, so
// nothing is told here.
func (e *Engine) giveHeldLostWorkers(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	prefix := fmt.Sprintf("%s:%d:", issue.Key, issue.Generation)
	marks, err := record.ProcessedUnder(ctx, tx, sinksLostWorkerSource, prefix)
	if err != nil {
		return err
	}
	for _, mark := range marks {
		kept := strings.SplitN(strings.TrimPrefix(mark, prefix), ":", 3)
		if len(kept) != 3 {
			return fmt.Errorf("give the workflow core the failure %q the hold of %s kept: want its role, claim and key", mark, issue.Key)
		}
		lost := coreworkflow.WorkerLost{Claim: kept[1], Role: kept[0], Limit: int64(e.launchFailureLimit())}
		if _, err := e.coreEvents.Request(ctx, tx, issue.Key, kept[2], coreworkflow.NewWorkerLost(0, lost)); err != nil {
			return err
		}
	}
	return nil
}

// holdSinksAtBoot holds, at the daemon's boot, each issue of the project whose change has not
// merged and whose plan in force at its generation records no needs among two or more tasks, with
// no one task that merges (HoldForSinks), a parked one among them: no writer of this release stores
// such a plan, but nothing checks stored rows again, and no load of such an issue may come first.
// Each issue so held logs its line, so the boot counts them all.
func (e *Engine) holdSinksAtBoot(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done {
			continue
		}
		if _, _, err := e.HoldForSinks(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}
