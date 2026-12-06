package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The end of a step's run follows from the record, at one point every fact passes, so that no way
// out of a step has to remember to end it. A run is one the store holds open: a start opens it,
// and the daemon's boot opens each run no start of this release counted before any fact applies
// (OpenUncountedRuns). It is over when (runOver):
//   - its issue no longer stands there: it has no record, or stands at another place, or in
//     another generation (standingStep);
//   - its place starts again (startStep): a new run of the place begins, as a return to work
//     starts the phase it stood in again at a new entry (ReturnToWork); or
//   - its issue is out of Legion's work (record.InLegionsWork), and the run is not a merge that
//     can still land (mergeCanLand): a stop keeps the issue's phase (R20 of
//     dispatch://INFRA-3320), so the stop, not a move of the phase, is what ends the run.
//
// The first and the last do not end the retro of a run whose retro after the close is open
// (record.RunRetro.Open): it runs after its issue left its phases, and its record ends first.
//
// The point is SettleFact, which intake.ApplyFact runs after a fact's last handler, in the fact's
// own transaction and before its commit, and which the boot reconcile's transaction runs the same
// way (intake.OpenSettlers), for the admission pass it applies. It reads the runs of the issues the
// fact touched — those whose record or pull request it wrote, which the store keeps
// (record.WithIssueWrites), and those whose run it named an end for (nameEnd) — and of no other
// issue, so what a fact reads grows with what it changed, never with the store. A start ends the
// over runs of its own issue first (startStep), so the end of the run an issue leaves reaches
// Dispatch before the start of the run it moves into.
//
// What the record does not hold, a fact names: the result of a move of the table and the step its
// work returns to (nameMoveEnd), and the end of a retro after a close (nameRetroEnd). Every other
// end is stopped, so a way out added later that names nothing still ends its run.

// runAt is one run of a step: its issue, the issue's generation, and the place of its step.
type runAt struct {
	issue      string
	generation uint64
	place      record.StepPlace
}

// factRuns is what one fact names of the runs it ends that the record does not hold: the end each
// move of the table names for the run it leaves. unrested is each ancestor a root stopped resting
// on in the fact (restEnded), which writes no record of the ancestor. settled says the fact's runs
// are settled already: an engine and the admission that holds it share one fact.
type factRuns struct {
	ends     map[runAt]StepEnd
	unrested []string
	settled  bool
	owesSlot bool
}

// factRunsKey is the context key of a fact's factRuns.
type factRunsKey struct{}

// errOutsideFact is a move named or a step started in a transaction no fact opened (OpenFact): its
// run's end would be decided nowhere.
var errOutsideFact = errors.New("a step's run is moved or started outside a fact's settle (workflow.Engine.OpenFact)")

// factRunsOf is the factRuns ctx carries, or errOutsideFact.
func factRunsOf(ctx context.Context) (*factRuns, error) {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		return nil, errOutsideFact
	}
	return runs, nil
}

// endOf is the end the fact named for run, and stopped where it named none.
func (runs *factRuns) endOf(run runAt) StepEnd {
	if end, ok := runs.ends[run]; ok {
		return end
	}
	return stepStopped
}

// OpenFact answers ctx carrying what the engine keeps of one fact while its handlers apply it: the
// ends its moves name, the issues its writes touch (record.WithIssueWrites) and the rows it queues
// with the fence their issue stood at then (record.WithFencedRows). A ctx that carries them
// already, opened by another engine of the same fact, is answered as it is (intake.Settler).
func (e *Engine) OpenFact(ctx context.Context) context.Context {
	if _, ok := ctx.Value(factRunsKey{}).(*factRuns); !ok {
		ctx = context.WithValue(ctx, factRunsKey{}, &factRuns{ends: map[runAt]StepEnd{}})
	}
	return record.WithFencedRows(record.WithIssueWrites(ctx))
}

// SettleFact settles the record the fact left, once its last handler has applied it, in its
// transaction (intake.Settler). First each parent held before its retro, in each project of an
// issue the fact wrote or of an ancestor a root stopped resting on in the fact (restEnded), has its
// retro started where nothing holds it any longer (releaseHeldParents). Then each run the fact
// left over ends (runOver): the runs of each issue the fact touched, the released parents among
// them, and of each issue whose run it named an end for (nameEnd) though it wrote no record of that
// issue, as the end of a retro after a close names one (retroReported). Last, every row the fact
// queued takes the fence its issue stands at now (record.Store.RefenceFactRows): a fact's own
// moves raise an issue's phase entry after rows of it are queued — a transition's status before
// its start, a return's notice before its worker's new entry — and each such row is the entry's
// the fact leaves the issue at, so none is a late effect of the entry it was queued beside. A
// freed agent goes to the step that waited longest for it (handOnAgents) before the queued rows
// take their final fences. A second settle of one fact settles nothing.
func (e *Engine) SettleFact(ctx context.Context, tx pgx.Tx) error {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok || runs.settled {
		return nil
	}
	runs.settled = true
	if err := e.releaseHeldParents(ctx, tx, slices.Concat(record.IssuesWritten(ctx), runs.unrested)); err != nil {
		return err
	}
	if err := e.settleRuns(ctx, tx, runs, append(record.IssuesWritten(ctx), runs.named()...), nil); err != nil {
		return err
	}
	if err := e.handOnAgents(ctx, tx, record.IssuesWritten(ctx)); err != nil {
		return err
	}
	return e.store.RefenceFactRows(ctx, tx)
}

// handOnAgents is the one place an agent a step of another task waits for is handed on, after each
// move and each start of the fact: so a move that frees an agent and a move that puts a step of the
// same agent at its task's place, in one fact, each had their own start first (Engine.start), and
// the step a move made ready in the same act waits behind the steps that waited longer. The issues
// of keys, each issue the fact wrote, that hold a step that waits for its agent are read first, in
// one query for them all (record.Store.IssuesWithAgentWaiters), so a fact that leaves no step
// waiting reads nothing more. For each of them, in the order the fact wrote them, each step of a
// running task that waits for its agent, the one that waited longest first
// (record.Store.AgentWaiters), is started where no running step of the issue holds its agent
// (handOn). An issue the record does not hold has no step to start, and the hand-on goes on to the
// next. An issue out of Legion's work starts nothing. An issue in
// awaiting_children hands agents on to the tasks that hold no start of the wait: where the plan's
// tasks hold starts of their own (record.StoredPlan.HoldsStarts), a running task that holds none
// works on at its own place while the issue waits on another task's start (record.StandingOfTask).
// Only a waiting step whose own start the wait holds is skipped (handOn): the return out of
// awaiting_children starts it then (ReturnFromChildren, Engine.start), and the settle of that
// return hands any freed agent on.
func (e *Engine) handOnAgents(ctx context.Context, tx pgx.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	waited, err := e.store.IssuesWithAgentWaiters(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !slices.Contains(waited, key) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || !record.InLegionsWork(*issue) {
			continue
		}
		waiting, err := e.store.AgentWaiters(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if len(waiting) == 0 {
			continue
		}
		for _, step := range waiting {
			if err := e.handOn(ctx, tx, key, step.Task); err != nil {
				return err
			}
		}
	}
	return nil
}

// handOn starts the step of task id of the issue keyed key that waits for its agent, where no
// running step of the issue holds that agent: the issue, the task's scope and the running steps
// are read again, since each start before it in the same settle changed the issue's running steps.
// The running steps are read on s.issue, the copy of the issue standing at the task's own place
// (record.Store.RunningSteps, as waitForAgent reads them), not on the stored issue: while the
// stored issue stands in awaiting_children holding another task's start, record.RunningOf answers
// no steps for it, whereas s.issue stands at its task's step and reads every running step of the
// issue. A running step of another task whose own start the children wait holds
// (record.StartHeldByChildren, on the stored issue and s.plan) has no start under way, so it does
// not hold its agent busy (agentBusyIn). A waiting step whose own start the children wait holds, by
// that same rule at the phase of its place (Walk.placePhase), as waitForAgent's scan of the waiters
// skips it, is skipped here, so its wait settles at the return. The step
// starts through Engine.start, the start of every step, which ends its wait where it waited longest
// for its agent (waitForAgent) and starts it under that agent's claim, raising the entry and
// telling the task the start that waited kept on its task's row (record.PlanTask.WaitedStart):
// a move back's report, reason and mark, a move forward's report of the step before, a return's
// task as written, with the phase the move left. Only a step waits for its agent, so the role it
// reads is the role of a step place, never the architect's at admitted. It clears no handoff: the
// caller whose start left the step waiting cleared the role's row where the task stands
// (clearHandoff) just before that start, which this start makes again. The row this start raises
// holds what was written on it during the wait: a person's decision of the round, which stands,
// and no review-App review, which decides nothing for a step that waits for its agent
// (earlierRound).
func (e *Engine) handOn(ctx context.Context, tx pgx.Tx, key, id string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	s, err := e.scopeOf(ctx, tx, *issue, id)
	if err != nil {
		return err
	}
	w := s.walk
	step, ok := w.stepAt(w.Place)
	agent := step.AgentName()
	if w.State != record.TaskRunning || w.Wait != record.StepWaitAgent || !ok || agent == "" ||
		record.StartHeldByChildren(*issue, s.plan, id, w.placePhase()) {
		return nil
	}
	running, err := e.store.RunningSteps(ctx, tx, s.issue)
	if err != nil {
		return err
	}
	if _, busy := agentBusyIn(running, *issue, s.plan, agent, id); busy {
		return nil
	}
	row, ok := s.plan.TaskOf(id)
	if !ok {
		return fmt.Errorf("hand agent %s of %s on to task %s: its plan holds no such task", agent, key, id)
	}
	role := w.endingRole(w.placePhase())
	e.logOnCommit(ctx, "workflow: a freed agent starts the step that waited for it", "issue", key, "tree", issue.Tree, "task", id,
		"place", placeWords(w.Place), "role", role, "agent", agent)
	return e.start(ctx, tx, s, role, row.WaitedStart)
}

// SlotOwedInFact reports whether the fact may owe a slot since admission last accounted for
// the project's owed marks. Admission still reads the binding, which another move may have ended.
func SlotOwedInFact(ctx context.Context) bool {
	runs, _ := factRunsOf(ctx)
	return runs != nil && runs.owesSlot
}

// SlotOwedAccounted records that admission has checked the project's live issues and cleared
// their owed marks. A later start of a held retro can set the flag again (noteSlotOwed).
func SlotOwedAccounted(ctx context.Context) {
	if runs, err := factRunsOf(ctx); err == nil {
		runs.owesSlot = false
	}
}

// noteSlotOwed records that admission should check for a slot owed by this fact at settle.
func noteSlotOwed(ctx context.Context) {
	if runs, err := factRunsOf(ctx); err == nil {
		runs.owesSlot = true
	}
}

// named is the key of each issue the fact named the end of a run of (nameEnd), in key order.
func (runs *factRuns) named() []string {
	keys := make([]string, 0, len(runs.ends))
	for run := range runs.ends {
		keys = append(keys, run.issue)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// nameMoveEnd names the end of the run issue stands in on w, the walk of its run, that a move on
// trigger into to, the place of the move's row, ends: the table's own result for the trigger, the
// step the work returns to, and the report handoff names (endOfTransition). The move names it on
// the issue as it stood, before the write that moves it.
func (e *Engine) nameMoveEnd(ctx context.Context, w Walk, issue record.Issue, trigger TriggerKind, to stepSite, handoff record.PhaseRow) error {
	step, ok := standingStep(w, issue)
	if !ok {
		return nil
	}
	return e.nameEnd(ctx, issue, step, endOfTransition(w, trigger, step.at, to, handoff))
}

// nameEnd names end as the end of the run of step, the step issue stands in, which the fact's
// settle writes (settleRuns): a move of the table's (nameMoveEnd), and the stop of a task, which
// ends its step as the stop says (stopTask).
func (e *Engine) nameEnd(ctx context.Context, issue record.Issue, step standing, end StepEnd) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.ends[runAt{issue: issue.Key, generation: issue.Generation, place: step.place}] = end
	return nil
}

// restEnded names ancestor as one a root stopped resting on in this fact (dispatch://INFRA-3320
// R8): the root left the workflow (tellRestingLeft), or its step's wait on ancestor's approval
// request ended (tellPendingEnded). A parent held before its retro waits for each root still in
// the workflow that rests on it (StartHeldRetro), and neither end writes a record of the
// ancestor, so the fact's settle reads the parents held before their retro in the ancestor's
// project as it reads those in the project of an issue the fact wrote (releaseHeldParents). A
// transaction no fact opened has no settle to read it in, and names nothing: the next admission
// pass of the held parent's project reads it again (admit's childrenWaits).
func (e *Engine) restEnded(ctx context.Context, ancestor string) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok && !slices.Contains(runs.unrested, ancestor) {
		runs.unrested = append(runs.unrested, ancestor)
	}
}

// settleStart ends, before a start of place on issue, each of the issue's runs that is over, the
// run of that place among them: so the end of the run the issue leaves, and of the run its place
// held, comes before the start that follows them.
func (e *Engine) settleStart(ctx context.Context, tx pgx.Tx, issue string, place record.StepPlace) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	return e.settleRuns(ctx, tx, runs, []string{issue}, &runAt{issue: issue, place: place})
}

// settleRuns ends each open run of keys that is over (runOver), with the end the fact named for it
// or stopped. starting is the place a start of one issue is about to begin (its generation unread),
// whose settle reads that issue alone (settleStart); nil is the fact's own settle (SettleFact). It
// alone ends a run (endStep, and endOffWalk for a run on no step of its walk, which both write the
// end through endRun). Every run it can end has an open row: a start writes it, and the daemon's
// boot writes it for each run no start of this release counted (OpenUncountedRuns), before any
// fact applies. It ends each run whose end rule holds, so an issue may have several runs open at
// once, each ended on its own.
func (e *Engine) settleRuns(ctx context.Context, tx pgx.Tx, runs *factRuns, keys []string, starting *runAt) error {
	issues := map[string]*record.Issue{}
	read := func(key string) (*record.Issue, error) {
		if issue, ok := issues[key]; ok {
			return issue, nil
		}
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		issues[key] = issue
		return issue, nil
	}
	var order []string
	for _, key := range keys {
		if !slices.Contains(order, key) {
			order = append(order, key)
		}
	}
	stored, err := e.store.StepRuns(ctx, tx, order)
	if err != nil {
		return err
	}
	// The plan of each run's own generation is read once for its issue and generation, for the end
	// rule (runOver) and the step the end is written for: nothing in the loop writes plan rows.
	type runOf struct {
		issue      string
		generation uint64
	}
	plans := map[runOf]*record.StoredPlan{}
	for _, row := range stored {
		if row.Run != record.RunOpen {
			continue
		}
		run := runAt{issue: row.Issue, generation: row.Generation, place: row.Place}
		now, err := read(row.Issue)
		if err != nil {
			return err
		}
		ranPlan, ok := plans[runOf{row.Issue, row.Generation}]
		if !ok {
			if ranPlan, err = e.store.Plan(ctx, tx, row.Issue, row.Generation); err != nil {
				return err
			}
			plans[runOf{row.Issue, row.Generation}] = ranPlan
		}
		restarted := starting != nil && starting.issue == row.Issue && starting.place == row.Place
		ended, err := e.runOver(ctx, tx, run, now, ranPlan, restarted)
		if err != nil {
			return err
		}
		if !ended {
			continue
		}
		stood := record.Issue{Key: row.Issue}
		if now != nil {
			stood = *now
		}
		// The run's own walk, at its generation, names the phase its place is the step of, so the
		// end is written for the step of that run's plan, whichever run the issue stands in now:
		// the walk of the run's task, read on its scope (scopeOrNoPlan).
		stood.Generation = row.Generation
		ran, onPlan := scopeOrNoPlan(stood, ranPlan, row.Place.Task)
		stood, w := ran.issue, ran.walk
		stood.Hold = nil
		var onWalk bool
		if onPlan {
			stood.Phase, onWalk = phaseAt(w, row.Place)
		}
		if !onWalk {
			if err := e.endOffWalk(ctx, tx, row, runs.endOf(run)); err != nil {
				return err
			}
			continue
		}
		site := placeNamed(record.TaskPlace{Kind: row.Place.Kind, Position: row.Place.Place}, stood.Phase)
		if err := e.endStep(ctx, tx, stood, w, site, runs.endOf(run)); err != nil {
			return err
		}
	}
	return nil
}

// offWalkEndedLine is the line endOffWalk logs. The tests that tell an end on no step of the walk
// from an end of a step on it read this constant, so a change of the words changes what they read
// and cannot leave them reading a line nothing logs.
const offWalkEndedLine = "workflow: a run on no step of the walk of its run is ended"

// endOffWalk ends row, an open run that is over and whose place no step of the walk of its own
// generation holds: the plan rows that named its step are gone, as the way back of a rollback
// drops them while a task's step runs, so no standing names its step, and endStep, which writes
// the end of the step a standing names, would write nothing and leave the run open for good. Its
// end is the record its start kept (record.IssueStepRun.Kept), written by endRun, the writer of
// endStep's ends too, so the two writes of the run agree. The log says why it ended. A row with no
// kept start's record breaks the store invariant: every writer of a row keeps the write in its
// transaction, so ending it without a record would mark it ended while Dispatch never learned it
// started.
func (e *Engine) endOffWalk(ctx context.Context, tx pgx.Tx, row record.IssueStepRun, end StepEnd) error {
	if row.Kept.ID == "" {
		return fmt.Errorf("end the off-walk run of %s %s/%s/%d: its open start row holds no kept record", row.Issue, row.Place.Task, row.Place.Kind, row.Place.Place)
	}
	ended, err := e.endRun(ctx, tx, row.Issue, row.Place, end, func(record.StepStart) record.StepRecord { return row.Kept })
	if err != nil || !ended {
		return err
	}
	e.logOnCommit(ctx, offWalkEndedLine, "issue", row.Issue, "generation", row.Generation,
		"task", row.Place.Task, "kind", row.Place.Kind, "place", row.Place.Place, "result", end.Result,
		"reason", "no step of the walk of its run holds its place: the plan rows that named its step are gone")
	return nil
}

// runOver is the end rule, the one answer to whether run is over. now is its issue as it stands
// (nil for none), stored the plan of run's issue at run's generation, which the caller read (nil
// for none), and restarted whether a start of its place is about to begin. A run is over when its
// issue has no record, or the task of its run stands at another place on the walk of its run or
// in another generation (standingStep, on the copy of the issue read for that task,
// scopeOrNoPlan, which a task its plan no longer holds has none of, and which a task its plan
// holds stands in no step of); when a start of its place begins; or when its
// issue is out of Legion's work, unless it is a merge that can still land (mergeCanLand).
// One run is none of these whatever the issue's standing: the retro of a run whose retro after
// the close is open (record.RunRetro.Open), which runs after the issue left its phases, at the
// run it is of, and ends by its report, its bound or a todo, each of which ends the record first.
// The record is read only where the rule of the standing answers over.
func (e *Engine) runOver(ctx context.Context, tx pgx.Tx, run runAt, now *record.Issue, stored *record.StoredPlan, restarted bool) (bool, error) {
	if restarted || now == nil {
		return true, nil
	}
	over, err := e.runOverByStanding(ctx, tx, run, *now, stored)
	if err != nil || !over || run.place.Kind != record.PlaceRetro {
		return over, err
	}
	retro, err := e.store.RunRetro(ctx, tx, run.issue, run.generation)
	if err != nil {
		return false, err
	}
	return retro == nil || !retro.Open(), nil
}

// runOverByStanding is runOver's rule of now, run's issue as it stands: it stands in another
// generation, or the task of run stands at another place on the walk of its run, read on the copy
// of now read for that task on stored, the plan of run's generation (scopeOrNoPlan), or the
// issue is out of Legion's work and run is no merge that can still land.
func (e *Engine) runOverByStanding(ctx context.Context, tx pgx.Tx, run runAt, now record.Issue, stored *record.StoredPlan) (bool, error) {
	if now.Generation != run.generation {
		return true, nil
	}
	s, onPlan := scopeOrNoPlan(now, stored, run.place.Task)
	view, w := s.issue, s.walk
	if !onPlan {
		return true, nil
	}
	if step, ok := standingStep(w, view); !ok || step.place != run.place {
		return true, nil
	}
	if record.InLegionsWork(now) {
		return false, nil
	}
	if !awaitsMerge(view) {
		return true, nil
	}
	canLand, err := e.mergeCanLand(ctx, tx, view)
	return !canLand, err
}

// uncountedRunOpen reads whether s's task stands in a run that no start of this release
// counted. The run is at the task's own place, is not over (runOver), is not the operator's
// (record.OperatorHolds), and its generation started (generationStarted).
func (e *Engine) uncountedRunOpen(ctx context.Context, tx pgx.Tx, s TaskScope) (runAt, bool, error) {
	issue, w := s.issue, s.walk
	step, ok := standingStep(w, issue)
	if !ok {
		return runAt{}, false, nil
	}
	run := runAt{issue: issue.Key, generation: issue.Generation, place: step.place}
	over, err := e.runOver(ctx, tx, run, &issue, s.plan, false)
	if err != nil || over {
		return run, false, err
	}
	operator, err := record.OperatorHolds(ctx, e.store, tx, issue)
	if err != nil || operator {
		return run, false, err
	}
	started, err := e.generationStarted(ctx, tx, issue)
	return run, started, err
}

// generationStarted says whether the run issue stands in has started. It has not while the issue
// waits for the promotion that starts it (record.AwaitsPromotion, over its chain and its own design
// gate): a run handed to Legion that waits in the line, whose first start is that promotion's.
// Every other issue that stands in a step started its run there. A record off todo, or waiting on
// a person, is no queued root (record.QueuedRoot), so it is answered before any read.
func (e *Engine) generationStarted(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Status != "todo" || issue.AwaitingPerson() {
		return true, nil
	}
	chains, err := record.ReadChainsOf(ctx, tx, e.store, issue.Project, []string{issue.Key})
	if err != nil {
		return false, err
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	holds := slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key })
	return !record.AwaitsPromotion(chains, issue, record.TreeGate{Steps: e.cfg.Steps, Rows: gates}, holds), nil
}

// mergeCanLand says whether a person can still merge the pull request of the task that
// merges, while its issue is out of Legion's work. The row's state is all it reads
// (record.Store.MergePullRequestRow).
func (e *Engine) mergeCanLand(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	pr, err := e.store.MergePullRequestRow(ctx, tx, member.Key)
	if err != nil {
		return false, err
	}
	return pr != nil && pr.State == record.PullRequestOpen, nil
}

// phaseAt is the phase whose step runs at place on w, the walk of the run: of its line (Walk.Line,
// phase.Order for a run with no plan rows), the phase of the position whose step (placeOnWalk) is
// at place, so of two steps that run as step, each its own. The line of the retro beside the merge
// (Walk.RetroBesideMerge) holds no retro, which runs beside the merge as a task of no phase at the
// task's retro place (Walk.PlaceOf), so the retro is read there too: the end of its step row is its
// step's end (endStep), as on every other line.
func phaseAt(w Walk, place record.StepPlace) (phase.Phase, bool) {
	at := func(stands record.TaskPlace, p phase.Phase) bool {
		step, _, _, ok := placeOnWalk(w, placeNamed(stands, p))
		return ok && step == place
	}
	for i, p := range w.Line {
		if at(placeAt(w.Line, i), p) {
			return p, true
		}
	}
	if retro, ok := w.PlaceOf(phase.Retro); ok && w.RetroBesideMerge && at(retro, phase.Retro) {
		return phase.Retro, true
	}
	return "", false
}
