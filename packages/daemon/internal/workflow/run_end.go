package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The end of a step's run follows from the record, at one point every fact passes, so that no way
// out of a step has to remember to end it. A run is one the store holds open: a start opens it,
// and the daemon's boot opens each run no start of this release counted before any fact applies
// (OpenUncountedRuns). It is over when (runOver):
//   - its issue no longer stands there: it has no record, or stands at another place, or in
//     another generation (standingStep);
//   - its place starts again (startStep): a new run of the place begins, as the promotion of a
//     tree admitted again starts a member's merger again; or
//   - its tree's run is over: the tree's root lingers, and the run is not a merge that can still
//     land in that tree (mergeCanLand).
//
// The first and the last do not end the retro of a run whose retro after the close is open
// (record.RunRetro.Open): it runs after its issue left its phases, and its record ends first.
//
// The point is SettleFact, which intake.ApplyFact runs after a fact's last handler, in the fact's
// own transaction and before its commit, and which two transactions of the daemon's own run the
// same way (intake.OpenSettlers): the boot reconcile's, for the admission pass it applies, and the
// outbox's settling, for each drop of a hand-over fence. It reads the runs of the issues the fact
// touched — those whose record, pull request or hand-over fence it wrote, which the store keeps
// (record.WithIssueWrites), those whose run it named an end for (nameEnd), and the members of a
// tree whose root it left lingering or whose linger it closed — and of no other issue, so what a
// fact reads grows with what it changed, never with
// the store. A start ends the over runs of its own issue first (startStep), so the end of the run
// an issue leaves reaches Dispatch before the start of the run it moves into.
//
// What the record does not hold, a fact names: the result of a move of the table and the step its
// work returns to (nameMoveEnd), the end of a retro after a close (nameRetroEnd), and the close of
// a tree's linger (closeLinger), which writes no
// record of its own. Every other end is stopped, so a way out added later that names nothing still
// ends its run.

// runAt is one run of a step: its issue, the issue's generation, and the place of its step.
type runAt struct {
	issue      string
	generation uint64
	place      record.StepPlace
}

// factRuns is what one fact names of the runs it ends that the record does not hold: the end each
// move of the table names for the run it leaves, and the trees whose linger it closed. unrested is
// each ancestor a root stopped resting on in the fact (restEnded), which writes no record of the
// ancestor's tree. settled says the fact's runs are settled already: an engine and the admission
// that holds it share one fact. owesSlot says the fact started a run whose phase keeps a slot,
// which no admission pass of the fact may have given a row (noteSlotOwed, SlotOwedInFact).
// beforeSettle is what the settle runs before its first write (BeforeSettle).
type factRuns struct {
	ends          map[runAt]StepEnd
	closed        map[string]bool
	unrested      []string
	settled       bool
	parentChanged bool
	owesSlot      bool
	beforeSettle  func(context.Context, pgx.Tx) error
}

// factRunsKey is the context key of a fact's factRuns.
type factRunsKey struct{}

// errOutsideFact is a move named, a linger closed or a step started in a transaction no fact opened
// (OpenFact): its run's end would be decided nowhere.
var errOutsideFact = errors.New("a step's run is moved, closed or started outside a fact's settle (workflow.Engine.OpenFact)")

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
// ends its moves name, the lingers it closes, and the issues its writes touch
// (record.WithIssueWrites). A ctx that carries them already, opened by another engine of the same
// fact, is answered as it is (intake.Settler).
func (e *Engine) OpenFact(ctx context.Context) context.Context {
	if _, ok := ctx.Value(factRunsKey{}).(*factRuns); !ok {
		ctx = pods.WithClaimRoles(ctx, e.claimRoles)
		ctx = context.WithValue(ctx, factRunsKey{}, &factRuns{ends: map[runAt]StepEnd{}, closed: map[string]bool{}})
	}
	return record.WithIssueWrites(ctx)
}

// StartTargetFact isolates a tentative new start from its surrounding fact's
// bookkeeping. The caller runs it under a store savepoint. Refusal discards this
// context, so outer settlement cannot act on rolled-back writes. A start may write
// issues of the target's own tree as well as the target: a re-admitted root's first
// run brings back the members its re-admission left (admit's returnOwedMembers).
// Success settles the runs of every issue it wrote; a write outside the tree is an
// error. It neither releases other parents nor hands agents on. Starts still pass
// startStep/settleStart and emit their ordinary required notices.
func (e *Engine) StartTargetFact(ctx context.Context, tx pgx.Tx, key string, start func(context.Context, pgx.Tx) error) error {
	target, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if target == nil {
		return fmt.Errorf("target start of %s found no issue", key)
	}
	runs := &factRuns{ends: map[runAt]StepEnd{}, closed: map[string]bool{}}
	ctx = record.WithFreshIssueWrites(context.WithValue(ctx, factRunsKey{}, runs))
	if err := start(ctx, tx); err != nil {
		return err
	}
	settled := []string{key}
	for _, written := range record.IssuesWritten(ctx) {
		if slices.Contains(settled, written) {
			continue
		}
		member, err := e.store.Issue(ctx, tx, written)
		if err != nil {
			return err
		}
		if member == nil || member.Tree != target.Tree {
			return fmt.Errorf("target start of %s wrote issue %s outside its tree %s", key, written, target.Tree)
		}
		settled = append(settled, written)
	}
	if len(runs.closed) != 0 || len(runs.unrested) != 0 {
		return fmt.Errorf("target start of %s attempted a tree continuation", key)
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if issue == nil || issue.Lingers() {
		return fmt.Errorf("target start of %s left no live issue", key)
	}
	// Neither a lingering root nor a closed linger can reach this call, so this
	// settlement reads only the issues the start wrote.
	return e.settleRuns(ctx, tx, runs, settled, nil)
}

// DispatchParentChangedInFact says the workflow saw a newer observation change its issue's
// parent, or first recorded an issue as a child of a live tree. That first recording can make
// queued roots adoptable even when their Dispatch ancestry is unchanged. Admission reads this
// after the workflow, when the stored parent and sequence may already be the observation's, so
// that write cannot hide a synchronous pass.
func DispatchParentChangedInFact(ctx context.Context) bool {
	runs, _ := ctx.Value(factRunsKey{}).(*factRuns)
	return runs != nil && runs.parentChanged
}

// SlotOwedInFact reports whether the fact started a run whose phase keeps a slot that no
// admission pass of the fact may have given a row: the retro of a held parent its settle released
// (StartHeldRetro). Admission's settlement of a transaction in which no admission operation ran
// reads the project only then (admit's Admission.SettleFact), and still reads whether the run
// holds a permit for its row.
func SlotOwedInFact(ctx context.Context) bool {
	runs, _ := ctx.Value(factRunsKey{}).(*factRuns)
	return runs != nil && runs.owesSlot
}

// noteSlotOwed records that the fact owes a slot at its settle (SlotOwedInFact). A transaction no
// fact opened records nothing.
func noteSlotOwed(ctx context.Context) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.owesSlot = true
	}
}

// BeforeSettle sets fn to run in the fact's settle (SettleFact), in the fact's transaction, before
// the settle writes anything: admission reads there whether the read its pass ended on still
// stands, which the settle's writes can end, and the engine settles as a settler of its own ahead
// of admission's (admit's Admission.OpenFact, intake.OpenSettlers). A fact holds one such fn, its
// admission's, so a second call replaces the first. A ctx no fact opened sets nothing.
func BeforeSettle(ctx context.Context, fn func(context.Context, pgx.Tx) error) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.beforeSettle = fn
	}
}

// SettleFact settles the record the fact left, once its last handler has applied it, in its
// transaction (intake.Settler): first what the fact set to read before the settle writes
// (BeforeSettle) runs, then each parent held before its retro whose tree the fact wrote an issue
// of, or whose tree holds an ancestor a root stopped resting on in the fact (restEnded), has its
// retro started where nothing holds it any longer (releaseHeldParents), and then each run
// the fact left over ends (runOver): the runs of each issue the fact touched, the released parents
// among them, of each issue whose run it named an end for (nameEnd) though it wrote no record of
// that issue, as the end of a retro after a close names one (retroReported), and of each member of
// a tree whose root the fact wrote and which lingers, or whose linger it closed. Then each agent
// the fact freed goes to the step that waited longest for it (handOnAgents), and last each step
// that waits for a join no task_branch row of its issue's generation makes is joined there
// (joinAgain). A second settle of one fact settles nothing.
func (e *Engine) SettleFact(ctx context.Context, tx pgx.Tx) error {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok || runs.settled {
		return nil
	}
	runs.settled = true
	if runs.beforeSettle != nil {
		if err := runs.beforeSettle(ctx, tx); err != nil {
			return err
		}
	}
	if err := e.releaseHeldParents(ctx, tx, slices.Concat(record.IssuesWritten(ctx), runs.unrested)); err != nil {
		return err
	}
	if err := e.settleAttestations(ctx, tx, slices.Concat(record.IssuesWritten(ctx), runs.named())); err != nil {
		return err
	}
	if err := e.settleRuns(ctx, tx, runs, append(record.IssuesWritten(ctx), runs.named()...), nil); err != nil {
		return err
	}
	if err := e.handOnAgents(ctx, tx, record.IssuesWritten(ctx)); err != nil {
		return err
	}
	return e.joinAgain(ctx, tx, record.IssuesWritten(ctx))
}

// joinAgain is the one place the join of a task's needs is queued again: of keys, each issue the
// fact wrote, each running task whose step waits for its join (record.StepWaitJoin) and whose join
// no task_branch row of the issue's generation and the task's attempt makes
// (record.Store.TaskBranchQueued) goes to Engine.start, which queues it at that generation. Each
// start of a task queues its join in the transaction that starts it, so such a step is one whose
// join was queued at a generation the issue has left: admission's re-admission carries a running
// task, its wait among it, to the next generation, and the row of the generation it left finishes
// without acting (the outbox's taskBranch), so nothing else would end the wait. The issues that
// hold such a step are read first, in one query for all of keys (record.Store.IssuesWithJoinWaiters).
// An issue the record does not hold has no step to join, and the join goes on to the next. An
// issue of a tree that lingers joins nothing, as no move starts anything there, and its plan is
// not read; and a step whose start the issue's wait on open Dispatch children holds
// (record.StartHeldByChildren) is skipped here, as handOn skips a step waiting for its agent, so
// its join queues at ReturnFromChildren.
func (e *Engine) joinAgain(ctx context.Context, tx pgx.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	waiting, err := e.store.IssuesWithJoinWaiters(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if !slices.Contains(waiting, key) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			continue
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if lingers {
			continue
		}
		stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			continue
		}
		merging, _ := stored.MergingTask()
		for _, row := range stored.Tasks {
			if row.State != record.TaskRunning || row.StepWait != record.StepWaitJoin {
				continue
			}
			s := scopeOfTask(*issue, stored, row, merging)
			if record.StartHeldByChildren(*issue, stored, row.Task, s.walk.placePhase()) {
				continue
			}
			queued, err := e.store.TaskBranchQueued(ctx, tx, key, issue.Generation, row.Task, row.JoinAttempt)
			if err != nil {
				return err
			}
			if queued {
				continue
			}
			w := s.walk
			e.logOnCommit(ctx, "workflow: the join of a step's task is queued again at its issue's generation", "issue", key, "tree", issue.Tree,
				"task", row.Task, "generation", issue.Generation, "attempt", row.JoinAttempt)
			if err := e.startWaited(ctx, tx, s, w.endingRole(w.placePhase()), row.WaitedStart); err != nil {
				return err
			}
		}
	}
	return nil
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
// next. An issue of a tree that lingers starts nothing, as no move does there. An issue in
// awaiting_children hands agents on to the tasks whose start the wait does not hold: the wait is
// the issue's (record.ChildrenWait), and a running task that stands at another phase than the start
// it holds works on at its own place while the issue waits (record.StandingOfTask).
// Only a waiting step whose start the wait holds is skipped (handOn): the return out of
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
		if issue == nil {
			continue
		}
		waiting, err := e.store.AgentWaiters(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if len(waiting) == 0 {
			continue
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if lingers {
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
// The agents are those waitForAgent reads (stepAgentsOfPlace), including every joined step. Running
// steps are read at the task's own standing (Engine.running over TaskScope.standing), not the
// issue's aggregate standing. A running step whose start the issue's children wait holds has no
// start under way and does not hold its
// agent busy (agentBusyIn). The same rule skips a waiting step held by the children wait, so that
// step starts only after the wait ends. The step
// starts through Engine.start, the start of every step, which ends its wait where it waited longest
// for its agent (waitForAgent) and starts it under that agent's claim, raising the entry and
// telling the task the start that waited kept on its task's row (record.PlanTask.WaitedStart):
// a move back's report, reason and mark, a move forward's report of the step before (only the
// commit of a deployment step whose verdict and summary the standing names, which this start reads
// again: deploymentReportInStanding), a return's task as written, with the phase the move left.
// Only a step waits for its agent, so the role it reads is the role of a step place, never the
// architect's at admitted. It clears no handoff: the caller whose start left the step waiting
// cleared the role's row where the task stands (clearHandoff) just before that start, which this
// start makes again. The row this start raises holds what was written on it during the wait: a
// person's decision of the round, which stands, and no review-App review, which decides nothing
// for a step that waits for its agent (earlierRound).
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
	agents := stepAgentsForStart(s)
	if w.State != record.TaskRunning || w.Wait != record.StepWaitAgent ||
		record.StartHeldByChildren(*issue, s.plan, id, w.placePhase()) {
		return nil
	}
	running, err := e.running(ctx, tx, s)
	if err != nil {
		return err
	}
	for _, placed := range agents {
		if _, busy := agentBusyIn(running, *issue, s.plan, placed.agents, id); busy {
			return nil
		}
	}
	row, ok := s.plan.TaskOf(id)
	if !ok {
		return fmt.Errorf("hand agents %v of %s on to task %s: its plan holds no such task", placedNames(agents), key, id)
	}
	role := w.endingRole(w.placePhase())
	e.logOnCommit(ctx, "workflow: a freed agent starts the step that waited for it", "issue", key, "tree", issue.Tree, "task", id,
		"place", placeWords(w.Place), "role", role, "agent", placedNames(agents))
	return e.startWaited(ctx, tx, s, role, row.WaitedStart)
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

// nameMoveEnd names the end of the run s's task stands in on its walk that a move on trigger into
// to, the place of the move's row, ends: the table's own result for the trigger, the step the work
// returns to, and the report handoff names (endOfTransition). The move names it on the task as it
// stood, before the write that moves it. At a join it names the end of the run of each step of it
// (standingSteps), leaving each end the join's own move named already by the step's own report
// (nameJoinEnds) as it is.
func (e *Engine) nameMoveEnd(ctx context.Context, s TaskScope, trigger TriggerKind, to stepSite, handoff record.PhaseRow) error {
	steps := standingSteps(s)
	for _, step := range steps {
		if len(steps) > 1 {
			named, err := e.endNamed(ctx, s.issue, step)
			if err != nil {
				return err
			}
			if named {
				continue
			}
		}
		if err := e.nameEnd(ctx, s.issue, step, endOfTransition(s.walk, trigger, step.at, to, handoff)); err != nil {
			return err
		}
	}
	return nil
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

// endNamed says whether the fact has named the end of the run of step, a step issue stands in.
func (e *Engine) endNamed(ctx context.Context, issue record.Issue, step standing) (bool, error) {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return false, err
	}
	_, ok := runs.ends[runAt{issue: issue.Key, generation: issue.Generation, place: step.place}]
	return ok, nil
}

// closeLinger names tree's linger closed by this fact, which the record keeps no mark of: the
// merge of a member it neither hands over nor leaves an open pull request can no longer land
// (mergeCanLand).
func (e *Engine) closeLinger(ctx context.Context, tree string) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.closed[tree] = true
	return nil
}

// restEnded names ancestor as one a root stopped resting on in this fact (dispatch://INFRA-3320
// R8): the root left the workflow (tellRestingLeft), or its step's wait on ancestor's approval
// request ended (tellPendingEnded). A parent held before its retro waits for each root still in
// the workflow that rests on it (StartHeldRetro), and neither end writes a record of the parent's
// tree, so the fact's settle reads ancestor's tree as it reads a tree the fact wrote
// (releaseHeldParents). A transaction no fact opened has no settle to read it in, and names
// nothing: the next admission pass of the held parent's project reads it again (admit's
// childrenWaits).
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
// whose settle reads that issue alone (settleStart); nil is the fact's own settle (SettleFact),
// which adds the members of each tree whose root among keys lingers, and of each tree whose linger
// the fact closed. It alone ends a run (endStep, and endOffWalk for a run on no step of its walk,
// which both write the end through endRun). Every run it can end has an open row: a start writes
// it, and the daemon's boot writes it for each run no start of this release counted
// (OpenUncountedRuns), before any fact applies. It ends each run whose end rule holds, so an issue
// may have several runs open at once, each ended on its own.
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
	if starting == nil {
		var trees []string
		for _, key := range order {
			issue, err := read(key)
			if err != nil {
				return err
			}
			if issue != nil && issue.Key == issue.Tree && issue.Lingers() {
				trees = append(trees, issue.Tree)
			}
		}
		for tree := range runs.closed {
			if !slices.Contains(trees, tree) {
				trees = append(trees, tree)
			}
		}
		slices.Sort(trees)
		for _, tree := range trees {
			members, err := e.store.TreeIssues(ctx, tx, tree)
			if err != nil {
				return err
			}
			for i := range members {
				member := members[i]
				issues[member.Key] = &member
				if !slices.Contains(order, member.Key) {
					order = append(order, member.Key)
				}
			}
		}
	}
	stored, err := e.store.OpenRuns(ctx, tx, order)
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
		place := row.Ref.Place()
		run := runAt{issue: row.Ref.Issue(), generation: row.Ref.Generation(), place: place}
		now, err := read(run.issue)
		if err != nil {
			return err
		}
		ranPlan, ok := plans[runOf{run.issue, run.generation}]
		if !ok {
			if ranPlan, err = e.store.Plan(ctx, tx, run.issue, run.generation); err != nil {
				return err
			}
			plans[runOf{run.issue, run.generation}] = ranPlan
		}
		restarted := starting != nil && starting.issue == run.issue && starting.place == place
		ended, err := e.runOver(ctx, tx, runs, run, now, ranPlan, restarted, read)
		if err != nil {
			return err
		}
		if !ended {
			continue
		}
		stood := record.Issue{Key: run.issue}
		if now != nil {
			stood = *now
		}
		// The run's own walk, at its generation, names the phase its place is the step of, so the
		// end is written for the step of that run's plan, whichever run the issue stands in now:
		// the walk of the run's task, read on its scope (scopeOrNoPlan), and the phase of the
		// run's place on it (phaseAt), which the end's site names.
		stood.Generation = run.generation
		ran, onPlan := scopeOrNoPlan(stood, ranPlan, place.Task)
		var ranAt phase.Phase
		var onWalk bool
		if onPlan {
			ranAt, onWalk = phaseAt(ran.walk, place)
		}
		if !onWalk {
			if err := e.endOffWalk(ctx, tx, row, runs.endOf(run)); err != nil {
				return err
			}
			continue
		}
		site := placeNamed(place.TaskPlace(), ranAt)
		if err := e.endStep(ctx, tx, row, ran.issue, ran.walk, site, runs.endOf(run)); err != nil {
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
// end is the record its start kept (record.Run.Kept), written by endRun, the writer of
// endStep's ends too, so the two writes of the run agree. The log says why it ended. A row with no
// kept start's record breaks the store invariant: every writer of a row keeps the write in its
// transaction, so ending it without a record would mark it ended while Dispatch never learned it
// started.
func (e *Engine) endOffWalk(ctx context.Context, tx pgx.Tx, row record.Run, end StepEnd) error {
	place := row.Ref.Place()
	if row.Kept.ID == "" {
		return fmt.Errorf("end the off-walk run of %s %s/%s/%d: its open start row holds no kept record", row.Ref.Issue(), place.Task, place.Kind, place.Place)
	}
	ended, err := e.endRun(ctx, tx, row, end, func(record.Run) record.StepRecord { return row.Kept })
	if err != nil || !ended {
		return err
	}
	e.logOnCommit(ctx, offWalkEndedLine, "issue", row.Ref.Issue(), "generation", row.Ref.Generation(),
		"task", place.Task, "kind", place.Kind, "place", place.Place, "result", end.Result,
		"reason", "no step of the walk of its run holds its place: the plan rows that named its step are gone")
	return nil
}

// issueReader reads the record of an issue by key, nil for none: the settle's read of the store as
// it stands, or the boot's (OpenUncountedRuns).
type issueReader func(key string) (*record.Issue, error)

// runOver is the end rule, the one answer to whether run is over. now is its issue as it stands
// (nil for none), stored the plan of run's issue at run's generation, which the caller read (nil
// for none), restarted whether a start of its place is about to begin, and read how its tree's
// root is read. A run is over when its issue has no record, or the task of its run stands at
// another place on the walk of its run or in another generation (standingStep, on the task's
// scope, scopeOrNoPlan, which a task its plan no longer holds has none of, and which a task its
// plan holds stands in no step of); when a start of its place begins; or when its
// tree's root lingers, unless it is a merge that can still land in that linger (mergeCanLand, whose
// closed lingers runs holds). One run is none of these whatever the issue's standing: the retro of
// a run whose retro after the close is open (record.RunRetro.Open), which runs after the issue left
// its phases, at the run it is of, while the tree lingers, and ends by its report, its bound or a
// todo, each of which ends the record first. The record is read only where the rule of the standing
// answers over.
func (e *Engine) runOver(ctx context.Context, tx pgx.Tx, runs *factRuns, run runAt, now *record.Issue, stored *record.StoredPlan, restarted bool,
	read issueReader) (bool, error) {
	if restarted || now == nil {
		return true, nil
	}
	over, err := e.runOverByStanding(ctx, tx, runs, run, *now, stored, read)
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
// generation, or the task of run stands at another place on the walk of its run, read on the scope
// of that task on stored, the plan of run's generation (scopeOrNoPlan), or its tree's root lingers
// and run is no merge that can still land in that linger. A task that stands at a join stands at
// the place of each step of it (standingSteps).
func (e *Engine) runOverByStanding(ctx context.Context, tx pgx.Tx, runs *factRuns, run runAt, now record.Issue, stored *record.StoredPlan,
	read issueReader) (bool, error) {
	if now.Generation != run.generation {
		return true, nil
	}
	s, onPlan := scopeOrNoPlan(now, stored, run.place.Task)
	if !onPlan {
		return true, nil
	}
	if !slices.ContainsFunc(standingSteps(s), func(step standing) bool { return step.place == run.place }) {
		return true, nil
	}
	root := &now
	if now.Tree != now.Key {
		var err error
		if root, err = read(now.Tree); err != nil {
			return false, err
		}
	}
	if root == nil || !root.Lingers() {
		return false, nil
	}
	if !s.awaitsMerge() {
		return true, nil
	}
	canLand, err := e.mergeCanLand(ctx, tx, runs, s.issue, *root)
	return !canLand, err
}

// uncountedRunOpen is the boot's answer (OpenUncountedRuns) to whether s's task, as read reads its
// tree, stands in an open run that no start of this release counted, and that run: the task stands
// in a step whose runs are recorded on its walk (standingStep), the end rule does not hold that run
// over (runOver, on s's plan), its tree is not the operator's, which runs no step of the workflow
// (record.OperatorHoldsTree), and its generation started a run (generationStarted).
func (e *Engine) uncountedRunOpen(ctx context.Context, tx pgx.Tx, runs *factRuns, s TaskScope, read issueReader) (runAt, bool, error) {
	issue := s.issue
	step, ok := standingStep(s)
	if !ok {
		return runAt{}, false, nil
	}
	run := runAt{issue: issue.Key, generation: issue.Generation, place: step.place}
	over, err := e.runOver(ctx, tx, runs, run, &issue, s.plan, false, read)
	if err != nil || over {
		return run, false, err
	}
	operator, err := record.OperatorHoldsTree(ctx, e.store, tx, issue)
	if err != nil || operator {
		return run, false, err
	}
	started, err := e.generationStarted(ctx, tx, issue, read)
	return run, started, err
}

// generationStarted says whether the run issue stands in has started, with its tree's root read
// by read. It has not while that root waits for the promotion that opens its tree
// (record.AwaitsPromotion): a root a re-admission or a hand-over put back in the line, whose
// carried phase starts its run at that promotion (admit's readmit), and each member such a
// re-admission left mid-phase, which the promotion starts again (admit's startMidPhaseMembers).
// The run a member stood in before ended with the linger the re-admission cleared, so the
// re-admission leaves the end rule (runOver) no linger to read, and this is the clause that holds
// such a member's run unstarted. Every other issue that stands in a step started its run there.
func (e *Engine) generationStarted(ctx context.Context, tx pgx.Tx, issue record.Issue, read issueReader) (bool, error) {
	root := &issue
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		var err error
		if root, err = read(issue.Tree); err != nil || root == nil {
			return true, err
		}
	}
	lifecycle, gate, err := record.RootFacts(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return false, err
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	holds := slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == root.Key })
	return !record.AwaitsPromotion(*root, lifecycle, gate, holds), nil
}

// mergeCanLand says whether member's merge, which awaits its landing in the tree root lingers, can
// still land there: while the linger runs and no fact has closed it, while member is left with a
// merge to land (mergeToLand: the pull request of its task that merges is open, or a link of its
// set holds its close), in merging or held from it for any reason, or where the close of root's
// linger handed it over, whose re-admission ends the merge's run instead. An open pull request of
// another task of member's plan is no merge that can land.
func (e *Engine) mergeCanLand(ctx context.Context, tx pgx.Tx, runs *factRuns, member, root record.Issue) (bool, error) {
	if record.Lingering(root, e.now()) && !runs.closed[root.Tree] {
		return true, nil
	}
	toLand, err := e.mergeToLand(ctx, tx, member)
	if err != nil || toLand {
		return toLand, err
	}
	handover, err := e.store.Handover(ctx, tx, member.Key)
	if err != nil {
		return false, err
	}
	return handover != nil && handover.Tree == root.Tree && handover.Generation == root.Generation, nil
}

// phaseAt is the phase whose step runs at place on w, the walk of the run: of its line (Walk.Line,
// phase.Order for a run with no plan rows), the phase of the position whose step (placeOnWalk) is
// at place, so of two steps that run as step, each its own. The line of the retro beside the merge
// (Walk.RetroBesideMerge) holds no retro, which runs beside the merge as a task of no phase at the
// task's retro place (Walk.PlaceOf), so the retro is read there too: the end of its step row is its
// step's end (endStep), as on every other line.
func phaseAt(w Walk, place record.StepPlace) (phase.Phase, bool) {
	at := func(stands record.TaskPlace, p phase.Phase) bool {
		s, ok := placeOnWalk(w, placeNamed(stands, p))
		return ok && s.place == place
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
