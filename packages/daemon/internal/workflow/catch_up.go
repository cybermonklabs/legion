package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// claimReady tells an architect at each launch the issues it owns. For a child's own architect it
// is the first instruction: a child's first phase start launches that architect with no task, and
// a re-entered child resumes its session. A tree's root architect is launched with the task its
// record derives (ArchitectStartTask, Engine.StartArchitect), which names the decisions kept while
// nobody in its tree could hear them (ParkedDecisionTask), or with none where the derivation gives
// none, and a re-admitted tree resumes its session. A retry that asks for a new session starts
// one (supervise's freshSession), as does any launch whose session no store holds any more
// (startFresh). So at each launch's ready the daemon sends it a catch-up notice of the issues it
// owns (QueueCatchUp) — a root architect its whole tree, a child's architect the child and every
// issue under it — and so does a start that finds the claim still running (the outbox's start), as
// the TypeScript daemon sends the overseer catch-up at every ready of an active root
// (onTreeReady). A relaunch in the same generation is told again: it may be an architect that died
// during the turn a catch-up started, resumed idle, or a fresh agent whose workspace was lost, and
// nothing else wakes either.
// The ready is one fact per launch (workflowRuntime.applyTerminal keys it by the claim's launch
// generation), so the boot's replay of a ready already applied tells nothing more, and one never
// applied tells it once. The catch-up a root architect's ready writes names every decision nobody
// else claims, so a decision a release left unclaimed reaches this architect here; one still
// claimed by a queued start or catch-up is that row's to settle. A child's names none: what a
// person decided while nobody could hear it is kept for the tree, and stays its root architect's.
// A tree that lingers or has left the workflow is told nothing, and so is the architect of an
// issue the daemon has not recorded — an operator's spawn of an issue no record of the project
// holds, the project's own or another project's, whose record the daemon's records do not read
// (internal/daemon's projectRecords), so its ready drops and queues no catch-up keyed by that
// issue — or of a child that has left the workflow or is done. A phase worker's ready is answered
// differently: a merge forward still owed to its role is asked again at a launch later than the one
// a row of the ask was last delivered at (askAgainAtLaunch), the worker another role's open merge
// holds is held again (holdSentWorker), and it is given its phase's task again when it holds that
// phase with no work pending (supervise.HoldsWork, readyWorkerTask). The ask and the task are the
// work of the claim that works the role's step (record.WorkerClaim), read once here for both, so
// the worker on a step is asked and given its task by the claim its row names.
//
// The catch-up a start writes in place of a launch (intake.ClaimReady.Paced) is a wake of the
// architect — it reads its whole context when the catch-up arrives, which is what the per-minute
// cap counts — so it takes its turn in the daemon's pacing: it is written held, with no due
// moment (record.CatchUpHeldAt), and joins the pacing's queue once this fact commits
// (Config.HoldCatchUp), whose let-out makes it due (dispatch://INFRA-5682 R1). The join is the
// commit's hook rather than a step of the fact, so a fact that rolls back spends no turn, and a
// start row that runs again after a crash joins once: the fact applies once for the row that
// wrote it. A launch's own ready is held to nothing, since the launch took its turn at the
// machine's gate (supervise's reserveWake); nor is any ready while the pacing is off.
//
// A launch's ready that carries what the last let-go of the architect's process ended
// (intake.ClaimReady.Relaunch) has its catch-up carry it (QueueCatchUp): the first turn of a
// relaunched architect can be this catch-up's rather than its prompt's, and the architect then
// reads that its subagent died with its issues. A prompt the claim's machine sends tells the same
// record and is what marks it told, so a catch-up that is held, superseded or never queued here
// costs nothing (dispatch://INFRA-3276 R3).
func (e *Engine) claimReady(ctx context.Context, tx pgx.Tx, fact intake.ClaimReady) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if fact.Role == claim.RoleArchitect {
		if err := e.conflictNoticesAtLaunch(ctx, tx, *issue, nil, fact, "", nil); err != nil {
			return intake.Result{}, err
		}
	} else {
		// The ready is of the claim of the worker on its step (record.WorkerClaim), read from one
		// read of the issue's phases rows, which the conflict notice, the ask and the hold, each for
		// the task its agent holds (agentTask), and the phase's task (readyWorkerTask) each take from
		// here, so a ready reads the rows once under the fact lock.
		workers, err := e.workersOf(ctx, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
		// The plan of the run is read once, for the conflict notice's, the ask's and the hold's task
		// (agentTask) and the scope of the ready's step (scopeOfStepOn).
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return intake.Result{}, err
		}
		// Two claims of one issue can hold one role (record.WorkerClaim): only the ready of the claim of the worker on
		// a step of the role (intake.ClaimReady.Claim, the role's own claim where it names none) asks
		// that step's merge forward again, holds its worker and gives it its phase's task. Of the
		// role's open steps, the one whose task's row names the ready claim is the ready's step
		// (readyStepOf), so two tasks whose steps one role works each answer their own claim's ready.
		ready, err := claimOf(*issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		scope, stepped, works, err := readyStepOf(*issue, stored, fact.Role, ready, workers)
		if err != nil {
			return intake.Result{}, err
		}
		if !works {
			return intake.Result{}, nil
		}
		if err := e.conflictNoticesAtLaunch(ctx, tx, *issue, stored, fact, ready, &workers); err != nil {
			return intake.Result{}, err
		}
		if err := e.askAgainAtLaunch(ctx, tx, *issue, stored, fact, ready, &workers); err != nil {
			return intake.Result{}, err
		}
		if err := e.holdSentWorker(ctx, tx, *issue, stored, fact.Role, &workers); err != nil {
			return intake.Result{}, err
		}
		if !stepped {
			return intake.Result{}, nil
		}
		return intake.Result{}, e.readyWorkerTask(ctx, tx, *issue, scope, fact, ready, workers)
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if issue.Lingers() || record.OutOfWorkflow(issue.Status) {
			return intake.Result{}, nil
		}
	} else {
		// A child's own record does not say whether its tree lingers: the close arms the linger on
		// the root alone (record.TreeLingers).
		if !record.InWorkflow(*issue) {
			return intake.Result{}, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
	}
	var hold func(id int64, issue string)
	if fact.Paced {
		hold = e.cfg.HoldCatchUp
	}
	if err := queueCatchUp(ctx, tx, e.store, e.cfg.Steps, *issue, fact.Launch, fact.Relaunch, e.now(), hold); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellOwedAfterCatchUp(ctx, tx, *issue, fact.Launch, toldByCatchUp)
}

// QueueCatchUp is the one composer of an architect's catch-up, which both the ready (claimReady)
// and a hand-over that finds a root with an architect to tell (HandOverKept) write through, so the
// two never compose one differently. It states what issue's architect owns as the record holds it
// (TreeCatchUp) — a root's whole tree, a child's own issue and every issue under it — for launch,
// the launch it was written for, so a failed forward of an older one is not queued again behind it
// (the outbox's rehold). The row is queued on issue's own key, and the outbox publishes it to
// issue's own architect and to no other (the daemon's noticeArchitect): a child's catch-up that
// reached the architect above it would be read there as that architect's own state. The issues it
// states are the record at the moment the row is queued; the outbox states them again when it
// delivers the row (the daemon's deliverNotice), from the same issue, so the architect reads the
// record as it stands then. The row still carries the whole of what it states as queued, not only
// what deliverNotice keeps of it, because an older daemon put back after a rollback delivers a
// queued row's payload as it stands (catch_up_delivery_test.go pins the queued payload for that
// reason).
//
// relaunch is what the last let-go of the architect's process ended, which a launch's ready
// carries while the claim's record of it is untold (intake.ClaimReady.Relaunch), and nil from
// every other caller; the notice carries it beside the tree (record.Notice.Relaunch), as the ready
// carried it: it says what ended before this launch, which no later read of the record makes
// truer, so the delivery's own read of the tree leaves it as it is. The copy tells nothing: the
// record is the claim's, and it is told at the confirmation of a prompt the claim's machine sends
// that tells the same record (supervise's confirm, Delivery.message), which the outbox's publish
// of this notice does not see.
//
// A catch-up an earlier launch never had delivered is dropped first (DropCatchUps), so the agent is
// given one catch-up, computed now. A root's names again the decisions the dropped one named — the
// drop releases them in this transaction — with any kept since. A catch-up that carries kept
// decisions is not dropped while any row of its telling — itself, the row it copies, or a re-held
// copy of either — holds a claim (a lease token), whatever its lease_until says: that row may still
// be running or publishing past its lease, and the decisions the catch-up claims are that telling's
// to settle, so this one names only what nobody claims. A child's names no decision: what
// a person decided while nobody could hear it is kept for the tree (ParkedDecisionTask keys it by
// tree) and stays the root architect's, so a child's catch-up carries no Kept. Each decision it
// names carries the person's words cut to texts.OneAct where it carries the words of one decision
// and to texts.EachOfSeveral each where it carries those of several (keptFacts, keptBound), named
// in the words object by their path with the person and the time; the row keeps them whole. A
// kept approval names its document as a dispatch:// link (stepRef), as the gates do.
// The notice goes through the outbox like any other, so it is held and re-held as they are.
//
// The catch-up is due now. The one the wake pacing holds is the paced ready's alone (claimReady,
// queueCatchUp): every other caller writes one no pacing holds (CatchUpTheTreesOwed for
// HandOverKept). Each writer of a catch-up tells the owner its owed acceptance after it by the
// ready's one rule (tellOwedAfterCatchUp): claimReady and Engine.CatchUpTheTreesOwed.
func QueueCatchUp(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, issue record.Issue, launch uint64,
	relaunch *texts.RelaunchFacts, now time.Time) error {
	return queueCatchUp(ctx, tx, store, steps, issue, launch, relaunch, now, nil)
}

// queueCatchUp is QueueCatchUp, and with a hold it writes the catch-up held instead: the row's
// next_at and the moment the notice carries are record.CatchUpHeldAt, which is no due moment,
// with now beside it as the moment the hold began (record.Notice.PacedAt, PacedFrom), and hold is
// called with the row's id once the transaction commits, which is where the daemon joins the row
// to its wake pacing's queue (Config.HoldCatchUp). The row keeps the moment of its own because a
// failed attempt rewrites next_at to its backoff: the moment is what keeps a ready from pulling
// the row forward before its turn (the daemon's releaseWaiting), and with the moment the hold
// began it is the wait in the line that wake writes when it runs (the daemon's wakeRan). Neither
// is written on a catch-up no pacing holds, which reports no wait, having had none.
func queueCatchUp(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, issue record.Issue, launch uint64,
	relaunch *texts.RelaunchFacts, now time.Time, hold func(id int64, issue string)) error {
	tree, err := TreeCatchUp(ctx, tx, records, steps, issue)
	if err != nil {
		return err
	}
	if _, err := records.DropCatchUps(ctx, tx, issue.Key); err != nil {
		return err
	}
	catchUp := catchUpFacts(issue.Generation, launch, tree)
	told := texts.CatchUpRecord{NoticeHead: texts.NoticeHead{Kind: texts.CatchUp, Issue: issue.Key}, CatchUp: &catchUp, Relaunch: relaunch}
	var kept *record.KeptDecisions
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		// A decision kept since the start's task was written (one a person made while the tree's
		// architect claim had ended, before this relaunch), and one a start or catch-up that
		// reached no architect handed over, are told here. The catch-up names only what no other
		// start or catch-up claims (a start still queued keeps its own), and claims what it names
		// in this transaction; its publish forgets those rows (the outbox's notice), but for a kept
		// approval that the told standing alone withholds from the text it is delivered with, which
		// stays KEPT (KeptApprovalWithheld), and a catch-up a newer one supersedes hands them to a
		// fresh catch-up (HandOverKept).
		if kept, _, err = keptOwed(ctx, tx, records, steps, issue.Key); err != nil {
			return err
		}
		if kept != nil {
			catchUp.Kept, told.Words = keptFacts(*kept)
			if kept.Approved > 0 {
				catchUp.Kept.Document = stepRef(issue.Key, kept.Step.OrSpec())
			}
		}
	}
	notice, err := record.NoticeOf(told)
	if err != nil {
		return err
	}
	if hold == nil {
		return EnqueueNaming(ctx, tx, records, issue.Key, issue.Tree, notice, kept, now)
	}
	notice.PacedAt, notice.PacedFrom = record.CatchUpHeldAt, now
	id, err := enqueueNamingID(ctx, tx, records, issue.Key, issue.Tree, notice, kept, record.CatchUpHeldAt)
	if err != nil {
		return err
	}
	store.OnCommit(ctx, func() { hold(id, issue.Key) })
	return nil
}

// catchUpFacts is tree, what an architect owns as TreeCatchUp read it, as the catch-up record
// names it (texts.CatchUpFacts), for the architect's issue at generation and the launch it was
// written for.
func catchUpFacts(generation, launch uint64, tree record.CatchUpTree) texts.CatchUpFacts {
	facts := texts.CatchUpFacts{Generation: generation, Launch: launch, HandedOver: tree.HandedOver, Carried: tree.Carried,
		Gates: make([]texts.CatchUpGate, 0, len(tree.Gates)), Issues: tree.Issues, Done: tree.Done, Unreleased: tree.Unreleased,
		Accepting: tree.Accepting}
	for _, gate := range tree.Gates {
		facts.Gates = append(facts.Gates, texts.CatchUpGate{Step: string(gate.Step), Gated: gate.Gated, Unregistered: gate.Unregistered,
			Document: gate.Document, Artifact: gate.Artifact, Version: gate.Version, Approved: gate.Approved, Open: gate.Open,
			Pending: gate.Pending, Basis: gate.Basis})
	}
	for _, resting := range tree.Resting {
		facts.Resting = append(facts.Resting, texts.CatchUpResting{Root: resting.Root, On: resting.On, Steps: record.StepNames(resting.Steps),
			Phase: resting.Phase})
	}
	return facts
}

// keptFacts is kept as a catch-up names it: each decision with the person's words cut to the bound
// keptBound gives, as the kept-decisions task cuts them (KeptDecisionsOf), and the words object
// that names each one by its path with the person, the time they wrote it and the count of the
// rest, or that more follows than the act's event carried. A kept approval names its step as the
// kept-decisions task does: the spec where an older daemon kept the approval with no step.
// QueueCatchUp names the approval's document, which the root's key gives.
func keptFacts(kept record.KeptDecisions) (*texts.KeptFacts, map[string]texts.WordsMeta) {
	facts := &texts.KeptFacts{}
	if kept.Approved > 0 {
		facts.KeptApproval = texts.KeptApproval{Step: string(kept.Step.OrSpec()), Artifact: kept.Artifact, Approved: kept.Approved, Latest: kept.Latest}
	}
	bound := keptBound(kept.Decisions)
	var words map[string]texts.WordsMeta
	for i, mark := range kept.Decisions {
		named := texts.DecisionMark{Ref: mark.Ref, At: mark.At, Issue: mark.Issue, Decision: string(mark.Decision), Actor: mark.Actor,
			Options: mark.Options, AnswerAt: mark.AnswerAt, More: mark.More, Seq: mark.Seq, Artifact: mark.Artifact, Version: mark.Version}
		if mark.Answer != "" {
			carried := mark.Carry(bound)
			named.Answer, named.More = carried.Text, carried.More
			if words == nil {
				words = map[string]texts.WordsMeta{}
			}
			words[keptAnswerPath(i)] = texts.WordsMeta{By: mark.Actor, At: mark.AnswerAt, Rest: carried.Rest, More: carried.More}
		}
		facts.Decisions = append(facts.Decisions, named)
	}
	return facts, words
}

// keptAnswerPath is the path, in a catch-up notice's words object, of the answer of the kept
// decision at place in the catch-up's kept decisions (texts.WordsPaths).
func keptAnswerPath(place int) string {
	return fmt.Sprintf("catch_up.kept.decisions[%d].answer", place)
}

// queuedRowCovers is whether a row the outbox already holds for this role covers its phase: a
// start of the phase that will still act, which carries the phase's task itself, or a stop that
// will still act, which is about to end the claim this ready came from. Both are StartFor's rule
// about queued rows (actingStop, queuedStartActs), read without its question about the claim's own
// liveness: this claim is live, which is precisely why it is being given its task. A start queued
// for news alone carries no task of the phase (startsWork), so it covers nothing, and the worker is
// given its task beside it.
func queuedRowCovers(run record.RoleRun, root record.Issue, current phase.Phase) bool {
	stop := actingStop(run, root)
	return stop != 0 || queuedStartActs(run, stop, current)
}

// readyWorkerTask gives a phase worker its owed entry, or its phase resume when this session has
// no recorded completion of that assignment.
//
// The conditions are the ones a resume by rule already uses (resume.go's booted), read for this
// one claim: the issue is recorded and in the workflow, the worker of one of its steps that take
// work is this claim's (readyStep) - token, the claim of the worker on the role the ready names
// (record.WorkerClaim), and workers, the issue's phases rows, which claimReady read once for the
// ready - its tree does not linger, and its phase's own terminating fact has not arrived
// (PhaseFinished) —
// a root whose pull request merged into another issue's branch stands in merging, since that
// merge moves nothing (record.PullRequest.MergedIntoIssueBase), and its merger must not be handed
// merging again at every launch. A claim of another project's issue finds no record
// here, as a claim of an issue nobody records finds none: the daemon's store reads no record of
// another project (internal/daemon's projectRecords). A claim that holds a task is left alone: it
// has work, and a second task would be a second prompt for work under way. So is a role a queued
// row already covers (queuedRowCovers).
//
// The ready gives an update-round replacement its unfinished task before the silence sweep.
// A matching completion record suppresses the automatic resume only for the same registered
// session and assignment. A worker whose phase is over is given nothing: the issue has left
// the phase for one its role does not work (RoleFor), or the phase's terminating fact has come
// (PhaseFinished). The ready does not read a phase row's completion (record.PhaseRow.CompletedAt),
// which the silence repair reads (PhaseWorkerOwedTurn): a merger that the boot relaunches with a
// READY completion still on its row is owed its merging task at its ready (cutoverMergerRepair).
//
// The daemon's own delivery of a relaunch's record is no task (supervise.HoldsTask), so a claim
// that holds that alone is read as holding nothing. The phase's task that this queues takes that
// delivery's place while no prompt of it waits on a result, or waits for its turn to end
// (supervise's queue), and carries the note in front of itself while the record is untold.
// A worker that came back holding only that delivery — its ready found it holding one from an
// earlier launch its agent never read — would otherwise be given no phase task at all. A task of
// news of the approved design alone is no work of the phase either (supervise.HoldsWork): it tells
// the worker what changed and nothing of what to do, so a claim that holds only that is given its
// phase's task too. An owed entry's task takes the news task's place while no turn has taken it,
// and carries that news itself (supervise's Machine.supersedes); the phase's resume delivery carries
// no entry, so it waits behind the news task until a turn has taken it. Nor is the task of a
// production check look whose look no longer holds (heldLookEnded, which reads the issue's check
// in this transaction): a tester or implementer whose check outlived the run's start can come back
// holding only an ended look's task, which its send drops, and the phase's task takes that task's
// place (supervise's queue).
//
// What such a claim is sent is decided by the entry its role's phases row names
// (record.PhaseRow.Entry), as admission reads it for the same decision (admit's
// owedEntryRoles): the whole row, from the ready's one read of the issue's rows (workers), so the
// row the rule is weighed against is the row whose work is sent. A claim
// behind that entry — the entry it was given is under the row's and no queued start carries that
// entry (OwedEntry) — is sent the work of that entry at that entry (sendOwedEntry, unmarked as
// SendOwedEntry sends it; claimReady holds the worker itself), which is the
// task the transition wrote when it raised the number. It is sent that rather than the phase's
// resume task because the resume says to carry the existing phase work on, and the work of an
// entry this claim was never given is work it does not have; the resume would also spend the turn
// on the wrong prompt, since the completion it answers with is refused as behind that entry and
// the entry's own task follows from the next admission pass or the entry sweep anyway.
//
// A level claim with no matching completion is sent the phase's resume task. The row names its
// current entry for fencing and provenance; its delivery keeps entry zero for the handshake.
// An owed entry's start takes the slot mark the slot rule gives its phase, as every start
// Engine.started builds does (StartOrOwe), so it waits for the issue's admission slot in a phase
// that keeps a slot and for none in accepting, retro or merging (record.KeepsSlot). Most often such an issue
// holds that slot already: a claim whose agent has just said it is ready is running, and
// admission has long since given its tree a slot. The one such issue at work that holds none is
// one that gave its row back to wait on another issue (admit's releaseSlotsForWaits,
// record.Issue.ReleasedForWaitAt), and the two branches still hold for it: the wait stops none of
// its work, so a level claim's resume is no new work and goes at once, while an owed entry's work
// is work the claim does not have, and its start waits until the issue holds a slot again, as the
// slot repair's does (admit's resumeSlottedWorkers). The rule is "Admission and the `legion`
// label" in docs/site/src/content/docs/legion/concepts.md. scope is the scope of the ready's step
// (readyStepOf): the open step of the role whose task's row names the ready claim, on that step's
// task at the phase its step runs as (scopeOfStepOn), on which the step's worker is given its task.
func (e *Engine) readyWorkerTask(ctx context.Context, tx pgx.Tx, issue record.Issue, scope TaskScope, fact intake.ClaimReady, token claim.Token,
	workers stepWorkers) error {
	if record.OutOfWorkflow(issue.Status) {
		return nil
	}
	role := fact.Role
	stood := issue.Phase
	issue = scope.issue
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || root.Lingers() {
		return err
	}
	finished, err := e.phaseFinished(ctx, tx, issue)
	if err != nil || finished {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, role)
	if err != nil {
		return err
	}
	// A claim holding only the daemon's own delivery of a relaunch's record, or only a task of news
	// alone, holds no work (above), and nor does one holding only the task of a production check
	// look that no longer holds (heldLookEnded).
	held := run.Claim
	if held == nil {
		return nil
	}
	if supervise.HoldsWork(held.Pending) {
		ended, err := e.heldLookEnded(ctx, tx, issue, *held.Pending)
		if err != nil || !ended {
			return err
		}
	}
	if queuedRowCovers(run, *root, issue.Phase) {
		return nil
	}
	row := phaseRowIn(workers.rows, issue, scope.walk, role)
	if OwedEntry(run, *root, row.Entry) {
		if err := e.sendOwedEntry(ctx, tx, scope, role, row, &workers, startMarks{}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a ready worker behind the entry its phases row names is sent that entry's work",
			"issue", issue.Key, "role", role, "phase", issue.Phase, "entry", row.Entry, "launch", fact.Launch)
		return nil
	}
	if held.CompletedPhase.Matches(held.Session, issue.GenerationOf("start", role), issue.Phase, scope.pullRequestTask(), row.Entry, held.WorkRevision) {
		return nil
	}
	// The resume task writes the reports of the steps before from the ready's read of the rows
	// (standingPart), so the composition reads them no second time.
	resume, err := e.resumeTaskFrom(ctx, tx, scope, &workers)
	if err != nil {
		return err
	}
	// The task of the reviewer, and of a review step of a role of the deployment or of the plan,
	// names its round from the ready's read of the rows, as the queue would name it from a read of
	// its own (queuedRow, RoundTask): the phase the issue stands in, as the record holds it, the
	// role's row, and the type the plan of the scope, the plan in force, gives that row's step.
	named := NamesTheRound(role)
	if named {
		other, err := otherReviewForRound(issue, stood, scope.plan, workers.rows, row)
		if err != nil {
			return err
		}
		resume = namingTheReviewRound(resume, role, stood, scope.plan, row, other)
	}
	worker, err := claimNamed(issue, role, token)
	if err != nil {
		return err
	}
	// The level claim's resume is enqueued directly (StartOrOwe says why), built by the one builder
	// of a phase worker's start (startRequest), so it names the plan task of its step, the claim of
	// its worker, the agent of its step and the generation of its role's start
	// (record.Issue.GenerationOf) as every other start of the step does; a reviewer's carries its
	// round named, so the queue adds none (startMarks.roundNamed).
	if err := e.enqueue(ctx, tx, issue.Key, startRequest(scope, role, worker, resume, row.Entry, startMarks{resumeTask: true, resend: true, roundNamed: named})); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a ready worker that holds its issue's phase with no work pending is given its phase's task",
		"issue", issue.Key, "role", role, "phase", issue.Phase, "launch", fact.Launch)
	return nil
}

// readyStep is the first open step of issue whose role is role (OpenStepsOf, in task id order),
// and false where none is: the one each reader of a role's open step that holds no claim of it
// takes (a ready's step is readyStepOf's, of its own claim). Each running step's worker is given
// its own, at the phase its step runs as (IssueAtStep), whichever phase the issue stands in.
func readyStep(issue record.Issue, role claim.Role) (record.RunningStep, bool) {
	for _, step := range issue.Running {
		if issue.TakesWork(step) && step.Role == role {
			return step, true
		}
	}
	return record.RunningStep{}, false
}

// readyStepOf is the scope of the ready's step: of issue's open steps whose role is role
// (OpenStepsOf, in task id order), the first whose task's row names the claim ready
// (scopeOfStepOn, ScopeWorker over workers' rows), so where two tasks each stand at a step of one
// role, the ready of each step's claim is that step's own; and whether ready is the worker. stepped
// says it found such a step. Where role has open steps and no row of theirs names ready, ready is
// no worker. Where role has no open step, ready is the worker where it is the claim role's row now
// names (stepWorkers.of), which the ready's conflict notice, ask and hold read there.
func readyStepOf(issue record.Issue, stored *record.StoredPlan, role claim.Role, ready claim.Token, workers stepWorkers) (scope TaskScope, stepped, works bool, err error) {
	open := false
	for _, step := range OpenStepsOf(issue) {
		if step.Role != role {
			continue
		}
		open = true
		if scope, err = scopeOfStepOn(issue, stored, step); err != nil {
			return TaskScope{}, false, false, err
		}
		var worker claim.Token
		if worker, err = ScopeWorker(scope, role, workers.rows); err != nil {
			return TaskScope{}, false, false, err
		}
		if worker == ready {
			return scope, true, true, nil
		}
	}
	if open {
		return TaskScope{}, false, false, nil
	}
	token, err := workers.of(role)
	return TaskScope{}, false, err == nil && token == ready, err
}

// openStepIn is the first step of open whose role is role, and false where none is.
func openStepIn(open []record.RunningStep, role claim.Role) (record.RunningStep, bool) {
	if at := slices.IndexFunc(open, func(step record.RunningStep) bool { return step.Role == role }); at >= 0 {
		return open[at], true
	}
	return record.RunningStep{}, false
}

// heldLookEnded says whether pending, the task a phase worker's claim holds, is the task of a
// production check look that no longer holds (record.LookHolds, against issue and its check read
// in tx): a look that ended, of a check that closed or of no check at that opening, or of an issue
// that runs again, which the issue of every ready phase worker does. Such a task is no work of the
// phase (the HoldsWork rule of dispatch://INFRA-3518): the claim's own send drops it (supervise's
// look fence), so a worker holding it alone would be sent nothing. A task of no look is never one.
func (e *Engine) heldLookEnded(ctx context.Context, tx pgx.Tx, issue record.Issue, pending supervise.Delivery) (bool, error) {
	if pending.CheckLook.Look <= 0 {
		return false, nil
	}
	check, err := e.store.ProductionCheckAt(ctx, tx, issue.Key, pending.CheckLook.OpenedAt)
	if err != nil {
		return false, err
	}
	return !record.LookHolds(&issue, check, pending.CheckLook, pending.LookID), nil
}

// TreeCatchUp is what issue's architect owns as the record holds it, the record half of a
// catch-up (record.CatchUpTree). A tree root's architect owns its whole tree: the catch-up says
// whether a hand-over created the root at this generation, and whether its old root's gate came
// with it, and each design-gate step the root must hold open, its document (stepDocuments, the
// start task's reading of the same rows: a dispatch:// link on the issue whose document the
// step's row is bound to, the old root's for a row a carried gate brought, or the bare artifact
// reference where the record does not say that issue, which the outbox names from Dispatch when
// it publishes the catch-up, NameCatchUpDocuments) and how it stands, with the ancestor's
// approval a step stands open on or the ancestor's request it waits on (record.CatchUpGate.Basis,
// Pending). The steps are the ones the tree's work waits on (record.TreeGate.Required), so a
// criteria row the architect registered beside a deployment that gates spec and not criteria is
// listed after the spec, gated as the spec is. A child's architect owns the child and every issue
// whose recorded parent chain reaches it (record.Beneath), at the child's own generation: a child
// registers no gate and no hand-over creates one, so its catch-up states no step and is neither
// handed over nor carried.
//
// Of the issues it owns, in key order, each one that is not done is named with its fields, and
// each done one by its key alone. Beside them come the children not yet released whole
// (unreleasedChildren), and the keys, in key order, of the issues waiting for this architect's
// acceptance (awaitingAcceptance). No worker runs in accepting, and the one phase-finished notice
// that moved an issue there went to the architect that owned the issue then: a root's ends
// undelivered while the root's architect claim has failed (the outbox's notice), and a child's
// went past its failed architect to the architect above it (the owner walk). So an architect that
// comes back learns of the wait from its catch-up alone, and the list says what is the
// architect's own to do.
//
// It names too, for each listed issue still in the workflow, in key order, the roots that rest on
// its approval and are still in the workflow (record.RestingRoots, dispatch://INFRA-3320 R8),
// read for all of them at once (record.RestingRootsOn), each with the steps of it that rest and
// the phase it stands in (record.CatchUpResting): their work holds that issue's acceptance and its
// close, and a resting-root notice that told of one is ended undelivered when the architect's
// claim has failed, as the phase-finished notice is, so the catch-up names them beside the
// accepting list.
//
// It is a pure read of the record in tx and writes nothing: the generation and the launch, and the
// kept decisions a catch-up names and claims, are QueueCatchUp's. It is called twice for one
// catch-up, each time for the issue the row is queued on: where the row is queued (QueueCatchUp),
// and where the outbox delivers it (the daemon's readNoticeTree, inside the delivery's own read of
// the tree), so what the architect reads is the record at the moment of delivery rather than at
// the moment the row was written (dispatch://INFRA-2819).
func TreeCatchUp(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, issue record.Issue) (record.CatchUpTree, error) {
	catchUp := record.CatchUpTree{Gates: []record.CatchUpGate{}}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		handed, err := ArchitectCarried(ctx, tx, store, issue)
		if err != nil {
			return record.CatchUpTree{}, err
		}
		if handed != nil {
			catchUp.HandedOver, catchUp.Carried = true, handed.GateCarried
		}
		gates, err := store.GatesOf(ctx, tx, issue.Key)
		if err != nil {
			return record.CatchUpTree{}, err
		}
		documents, err := stepDocuments(ctx, tx, store, gates)
		if err != nil {
			return record.CatchUpTree{}, err
		}
		gated := classify.TreeSteps(steps, gates)
		required := record.TreeGate{Steps: steps, Rows: gates}.Required()
		catchUp.Gates = make([]record.CatchUpGate, 0, len(required))
		for _, step := range required {
			stated := record.CatchUpGate{Step: step, Gated: slices.Contains(gated, step), Document: stepRef(issue.Key, step)}
			if recorded, ok := gates[step]; ok {
				// Whether the step is open is the standing the tree was last told
				// (record.ToldStanding), as every text says it (dispatch://INFRA-6065).
				stated.Artifact, stated.Version, stated.Open = recorded.ArtifactID, recorded.LatestVersion, record.ToldStanding(recorded)
				// A step open on an ancestor's approval holds the version the root registered as
				// its ApprovedVersion, which no person approved, so it states no approved version:
				// the basis beside it is what opened the step (dispatch://INFRA-3320, R2).
				if recorded.ApprovedVersion != nil && !recorded.OnBasis() {
					stated.Approved = *recorded.ApprovedVersion
				}
				if recorded.Basis != nil {
					stated.Pending, stated.Basis = recorded.PendingOnBasis(), record.CatchUpBasisOf(*recorded.Basis)
				}
				stated.Document = documents[step]
			} else {
				stated.Unregistered = true
			}
			catchUp.Gates = append(catchUp.Gates, stated)
		}
	}
	members, err := store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return record.CatchUpTree{}, err
	}
	owned := map[string]bool{issue.Key: true}
	for _, under := range record.Beneath(issue, members) {
		owned[under.Key] = true
	}
	catchUp.Issues = make([]record.CatchUpIssue, 0, len(owned))
	var accepting []record.Issue
	var live []string
	for _, member := range members {
		if !owned[member.Key] {
			continue
		}
		if member.Phase == phase.Done && member.Status == record.DoneStatus {
			catchUp.Done = append(catchUp.Done, member.Key)
			continue
		}
		listed := record.CatchUpIssue{Key: member.Key, Title: member.Title, Phase: member.Phase, Status: member.Status}
		if member.Phase == phase.Step {
			listed.StepRole = member.WorkerAt(phase.Step)
		}
		if member.Parent != nil {
			listed.Parent = *member.Parent
		}
		catchUp.Issues = append(catchUp.Issues, listed)
		if !record.InWorkflow(member) {
			continue
		}
		if member.Phase == phase.Accepting {
			accepting = append(accepting, member)
		}
		live = append(live, member.Key)
	}
	if catchUp.Unreleased, err = unreleasedChildren(ctx, tx, store, issue.Project, owned, members); err != nil {
		return record.CatchUpTree{}, err
	}
	if catchUp.Accepting, err = awaitingAcceptance(ctx, tx, store, issue, accepting); err != nil {
		return record.CatchUpTree{}, err
	}
	resting, err := record.RestingRootsOn(ctx, tx, store, live)
	if err != nil {
		return record.CatchUpTree{}, err
	}
	// Each resting root is named on the issue whose approval it rests on: the daemon refuses the
	// sign-off and the close of that issue, and holds its retro where its task has no acceptance
	// step, while any of them is in the workflow; each root's own architect, or a person, moves it,
	// which the architect's prompt says.
	for _, key := range live {
		for _, root := range resting[key] {
			catchUp.Resting = append(catchUp.Resting, record.CatchUpResting{Root: root.Key, On: key, Steps: root.Steps, Phase: root.Phase})
		}
	}
	return catchUp, nil
}

// stepDocuments is the document each of rows, a root's design gate rows by step, is bound to, by
// step: the step's dispatch:// link (stepRef) on the issue whose document the row's artifact is.
// That is the issue the row records (record.DesignGate.DocumentIssue), which a root's own
// registration and a carry that knew it write, and, for a row that records none (one a daemon
// before the column wrote, a carry of a row whose issue nothing said), the issue the store's rows
// on the same artifact say (record.Store.DocumentIssues): the document's own registration, the
// row of an issue that is no root carried in with its gate, and any row that records it. A row
// neither says, a carried copy whose old root's rows are gone (a re-admission of that root
// cleared them) or were a copy themselves, names the bare artifact reference
// (texts.ArtifactReference) rather than a document that may be another issue's, and the daemon
// names it from Dispatch when the outbox runs the start row and queues the task (and when rootTask
// writes a queued task again at its send), when the outbox publishes the catch-up, and when the
// claim sends a task of news (NameStartDocuments, NameCatchUpDocuments, NameNewsDocuments). The
// architect-start task (ArchitectStartOf), the catch-up (TreeCatchUp) and the news of an approved
// design (GateDocuments) all read it, so they name one document for one row whatever daemon wrote
// the row.
func stepDocuments(ctx context.Context, tx pgx.Tx, store record.Store, rows map[record.DesignStep]record.DesignGate) (map[record.DesignStep]string, error) {
	var unnamed []string
	for _, row := range rows {
		if row.DocumentIssue == "" {
			unnamed = append(unnamed, row.ArtifactID)
		}
	}
	var issues map[string]string
	if len(unnamed) > 0 {
		var err error
		if issues, err = store.DocumentIssues(ctx, tx, unnamed); err != nil {
			return nil, err
		}
	}
	documents := make(map[record.DesignStep]string, len(rows))
	for step, row := range rows {
		issue := row.DocumentIssue
		if issue == "" {
			issue = issues[row.ArtifactID]
		}
		if issue == "" {
			documents[step] = texts.ArtifactReference(row.ArtifactID)
			continue
		}
		documents[step] = stepRef(issue, step)
	}
	return documents, nil
}

// GateDocuments is stepDocuments for a text the daemon builds outside the workflow: the news of an
// approved design, which the daemon's send reads in its own transaction (the daemon's
// readNewsAtSend). So the news names a gate row's document by the one rule the architect-start
// task and the catch-up name it by, and the bare artifact reference that rule gives is named from
// Dispatch where the daemon sends the task (NameNewsDocuments).
func GateDocuments(ctx context.Context, tx pgx.Tx, store record.Store, rows map[record.DesignStep]record.DesignGate) (map[record.DesignStep]string, error) {
	return stepDocuments(ctx, tx, store, rows)
}

// NameCatchUpDocuments names, in catchUp, a catch-up as QueueCatchUp queued it, each gate step's
// document that it gives as the bare artifact reference (stepDocuments) as the step's document of
// the issue issueOf answers holds the artifact, where it answers one (namedDocument), as
// NameStartDocuments names the start task's. issueOf is the outbox's read of Dispatch when it
// publishes the catch-up, outside any transaction; a step it answers nothing for keeps the bare
// reference.
func NameCatchUpDocuments(catchUp *record.CatchUp, issueOf func(artifact string) (string, bool)) {
	for i, gate := range catchUp.Gates {
		catchUp.Gates[i].Document = namedDocument(gate.Document, gate.Step, issueOf)
	}
}

// NameNewsDocuments names, in documents, a tree's gate documents as GateDocuments read them for
// the news of an approved design (News.Documents), each one it gives as the bare artifact
// reference as the step's document of the issue issueOf answers holds the artifact, where it
// answers one (namedDocument), as the catch-up's are named (NameCatchUpDocuments). issueOf is the
// daemon's read of Dispatch where it sends the task (the daemon's designNews), outside any
// transaction; a step it answers nothing for keeps the bare reference.
func NameNewsDocuments(documents map[record.DesignStep]string, issueOf func(artifact string) (string, bool)) {
	for step, document := range documents {
		documents[step] = namedDocument(document, step, issueOf)
	}
}

// namedDocument is document, the document of a gate row of step as stepDocuments gives it, named as
// step's document of the issue issueOf answers holds its artifact where it is the bare artifact
// reference and issueOf answers one, and as it is otherwise: the catch-up's naming
// (NameCatchUpDocuments) and the news's (NameNewsDocuments) are this one.
func namedDocument(document string, step record.DesignStep, issueOf func(artifact string) (string, bool)) string {
	artifact, bare := texts.ArtifactOfReference(document)
	if !bare {
		return document
	}
	if issue, ok := issueOf(artifact); ok {
		return stepRef(issue, step)
	}
	return document
}

// unreleasedChildren is each child of project the Dispatch mirror shows under an issue of owned,
// the issues an architect owns, that its architect filed and has not released: the daemon holds no
// record of it, in this tree or any other, and it still holds work (record.ChildOpen of a child
// with no record), with its parent and its Dispatch status, in the order Store.DispatchChildren
// reads them within each parent (status, rank, key). A child of members, the tree's records, is
// released; the mirror's other children of project are read by key, once. A child of another
// project (claim.KeyOfProject) is none: it runs as the top of a tree of its own in its own project,
// which no release of this architect's moves.
func unreleasedChildren(ctx context.Context, tx pgx.Tx, store record.Store, project string, owned map[string]bool,
	members []record.Issue) ([]texts.UnreleasedChild, error) {
	parents := slices.Sorted(maps.Keys(owned))
	children, err := store.DispatchChildren(ctx, tx, parents)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]bool, len(members))
	for _, member := range members {
		recorded[member.Key] = true
	}
	type parentRow struct {
		parent string
		row    record.DispatchIssueRow
	}
	var unrecorded []parentRow
	for _, parent := range parents {
		for _, child := range children[parent] {
			if !recorded[child.Key] && claim.KeyOfProject(project, child.Key) {
				unrecorded = append(unrecorded, parentRow{parent: parent, row: child})
			}
		}
	}
	if len(unrecorded) == 0 {
		return nil, nil
	}
	keys := make([]string, len(unrecorded))
	for i, child := range unrecorded {
		keys[i] = child.row.Key
	}
	elsewhere, err := store.IssuesOf(ctx, tx, project, keys)
	if err != nil {
		return nil, err
	}
	for _, other := range elsewhere {
		recorded[other.Key] = true
	}
	var unreleased []texts.UnreleasedChild
	for _, child := range unrecorded {
		if !recorded[child.row.Key] && record.ChildOpen(child.row, nil) {
			unreleased = append(unreleased, texts.UnreleasedChild{Key: child.row.Key, Parent: child.parent, Status: child.row.Status})
		}
	}
	return unreleased, nil
}

// awaitingAcceptance is the keys, in the order given, of accepting — issues of issue's tree that
// wait in accepting and are still in the workflow — whose acceptance is issue's architect's: the
// architect the phase-finished notice that moved each there goes to, which is the owner walk from
// the issue itself over the architect claims this transaction reads (record.ReadOwnerWalk). So a
// root's architect is not asked to accept an issue whose own architect, or an architect between
// the two, holds its role, and is asked to accept one whose architects up to the root have all
// failed, retired, never started, or been suspended by anyone but the idle release — the workflow,
// the operator or the controller alike — whose suspended claim still holds its role
// (supervise.HoldsRole). An issue whose key makes no claim token has no architect, so the walk
// makes it the tree root's to accept. No claim is read when nothing waits.
func awaitingAcceptance(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, accepting []record.Issue) ([]string, error) {
	if len(accepting) == 0 {
		return nil, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	architect, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	walk, err := record.ReadOwnerWalk(ctx, store, tx, project, issue.Tree)
	if err != nil {
		return nil, err
	}
	awaiting := make([]string, 0, len(accepting))
	for _, waiting := range accepting {
		owner, err := walk.Architect(waiting, false)
		if err != nil {
			return nil, err
		}
		if owner == architect {
			awaiting = append(awaiting, waiting.Key)
		}
	}
	return awaiting, nil
}
