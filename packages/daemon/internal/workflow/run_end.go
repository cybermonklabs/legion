package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// outbox's settling, for each drop of a hand-over fence. There the workflow core ends the issue's
// own runs that are over by the first rule, of every generation (CoreEvents.Settle, the core's
// endOverRuns): the runs of each issue the fact touched — whose record, pull request or hand-over
// fence it wrote, which the store keeps (record.WithIssueWrites), and whose run it named an end for
// (nameEnd). The engine ends what the last rule ends, which the core leaves to it: the runs of the
// members of a tree whose root the fact left lingering or whose linger it closed (settleRuns, the
// whole rule for a member the core does not settle, the linger alone for one it does). So what a
// fact reads grows with what it changed, never with the store. A start ends the over runs of its own
// issue first (startStep), so the end of the run an issue leaves reaches Dispatch before the start
// of the run it moves into.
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
// ancestor's tree. handOffs are the starts the fact's settle hands the workflow core (handOff), and
// after the parts of moves that read the start a move made, which wait for the issue's handed starts
// (afterStarts). settled says the fact's runs are settled already: an engine and the admission that
// holds it share one fact. endedRuns is each issue a run of which the workflow core's settle ended
// (EndRun), whose next change the settle judges again (changeAfterRunEnds). carried is what each
// return the workflow core carried in the fact carries for its task (CarryReturn), keyed by the
// issue's key and the task, which the start of the place that return reaches names (EnterStep).
// slotStarts is each issue the settle wrote a start of that waits for a slot (SlotStartsAtSettle).
// owesSlot says a held retro may need its permitted run's row back (SlotOwedInFact).
// beforeSettle reads the standing the admission pass used before settlement writes change it.
// backward is the task of each issue whose move back the fact requests (requestBack), "" where
// the request names none.
type factRuns struct {
	ends          map[runAt]StepEnd
	closed        map[string]bool
	unrested      []string
	handOffs      []handOff
	after         []afterStart
	settled       bool
	parentChanged bool
	owesSlot      bool
	beforeSettle  func(context.Context, pgx.Tx) error
	endedRuns     map[string]bool
	carried       map[string][]record.Defect
	slotStarts    []string
	backward      map[string]string
}

// afterStart is a part of a move of issue that reads the start the move made (afterStarts).
type afterStart struct {
	issue string
	then  func(context.Context, pgx.Tx) error
}

// afterStarts holds then, a part of a move of issue that reads what the move's start wrote (the
// check of owed news, queueMovedNews; the merge forward's hold of the started worker,
// mergeForwardOnEntry), where ctx's fact holds a start of issue for the workflow core: that start is
// made, or held on the core's wait for its agent, only at the fact's settle (giveStarts), which runs
// then once it has given the core every start of issue it holds, in the order the fact held them.
// It says whether it held then; where it did not, the caller goes on at once. then runs on the
// settle's transaction, never on the one its move held: a move a joined write made ran under a
// savepoint (store.TransactWith), which is released, and so closed, before the fact settles.
func afterStarts(ctx context.Context, issue string, then func(context.Context, pgx.Tx) error) bool {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok || !runs.handsOff(issue) {
		return false
	}
	runs.after = append(runs.after, afterStart{issue: issue, then: then})
	return true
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

// requestBack marks the fact as the move back of task of issue a worker or the owner requested
// (Engine.backward): the workflow core enters that move with no report, as it enters a return it
// makes on its own, and its send_back names TriggerBackward (EnterStep, requestedBack).
func (runs *factRuns) requestBack(issue, task string) {
	if runs.backward == nil {
		runs.backward = map[string]string{}
	}
	runs.backward[issue] = task
}

// requestedBack says whether the fact requests the move back of task id of issue (requestBack),
// where the request names that task or none.
func (runs *factRuns) requestedBack(issue, id string) bool {
	task, ok := runs.backward[issue]
	return ok && (task == "" || task == id)
}

// OpenFact answers ctx carrying what the engine keeps of one fact while its handlers apply it: the
// ends its moves name, the lingers it closes, and the issues its writes touch
// (record.WithIssueWrites). A ctx that carries them already, opened by another engine of the same
// fact, is answered as it is (intake.Settler).
func (e *Engine) OpenFact(ctx context.Context) context.Context {
	if _, ok := ctx.Value(factRunsKey{}).(*factRuns); !ok {
		ctx = context.WithValue(ctx, factRunsKey{}, &factRuns{ends: map[runAt]StepEnd{}, closed: map[string]bool{}, endedRuns: map[string]bool{}})
	}
	return record.WithIssueWrites(ctx)
}

// StartTargetFact isolates a tentative start from the surrounding fact. The caller runs it under
// a savepoint (pg.Savepoint), so a refusal discards both the writes and the isolated bookkeeping.
// A root's re-admission may return members of its own tree; a write outside that tree is an error.
// The workflow core materializes the handed starts and ends over runs before verify proves the
// start, but no general settlement releases held parents or hands agents to other work.
func (e *Engine) StartTargetFact(ctx context.Context, tx pgx.Tx, key string, start, verify func(context.Context, pgx.Tx) error) error {
	target, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if target == nil {
		return fmt.Errorf("target start of %s found no issue", key)
	}
	runs := &factRuns{ends: map[runAt]StepEnd{}, closed: map[string]bool{}, endedRuns: map[string]bool{}}
	ctx = record.WithFreshIssueWrites(context.WithValue(ctx, factRunsKey{}, runs))
	if err := start(ctx, tx); err != nil {
		return err
	}
	handed := runs.handedOffIssues()
	if err := e.giveStarts(ctx, tx, runs, ""); err != nil {
		return err
	}
	if len(runs.closed) != 0 || len(runs.unrested) != 0 {
		return fmt.Errorf("target start of %s attempted a tree continuation", key)
	}
	var settled []string
	for _, written := range slices.Concat([]string{key}, record.IssuesWritten(ctx), handed, runs.named()) {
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
		if written == key && member.Lingers() {
			return fmt.Errorf("target start of %s left no live issue", key)
		}
		settled = append(settled, written)
	}
	for _, written := range settled {
		// An empty task and place match no run. This event ends over runs without
		// applying the core's general settle or releasing any of its waits.
		if err := e.settleStart(ctx, tx, written, "", record.TaskPlace{}, 0, ""); err != nil {
			return err
		}
	}
	if verify != nil {
		return verify(ctx, tx)
	}
	return nil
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
// transaction (intake.Settler). BeforeSettle runs before any settlement writes. The workflow core
// is the one settler of each issue's own objects:
// for each issue the fact wrote (record.IssuesWritten), and each whose run it named an end for
// (nameEnd) though it wrote no record of that issue, as the end of a retro after a close names one
// (retroReported), the starts the fact made of the issue's steps go to the core, which decides each
// (CoreEvents.Start, giveStarts), and the core settles the issue (CoreEvents.Settle): its
// attestations, its own runs that are over, of every generation and the boot's uncounted ones among
// them, its own retro held for its children, and its own join waits a re-admission carried. Where
// that settle ended a run of the issue, in any phase, the start of its next change is judged again
// then (changeAfterRunEnds), since a next change waits for no run of its issue to be open
// (startChangeIfDue). Once each start the turn handed is given (giveStarts), the starts the settles
// made among them, the core hands on the agents the fact freed of each issue the turn settled
// (CoreEvents.AgentAvailable), as the engine's own settle handed them on after its starts
// (handOnAgents): a start the settle made waits behind each start held for its agent already, and
// stops holding that agent as it does, so the hand-on then starts the earliest held start whose
// agent is free. What the engine settles of the
// issues around them, before the core settles them, is the tree's part, which no core decides yet
// (settleBeside). An issue a settle writes is settled in turn, and so is each issue a handed start
// of a later turn is of. A second settle of one fact settles nothing.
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
	settled := map[string]bool{}
	lingered := map[string]bool{}
	for {
		var own []string
		for _, key := range slices.Concat(record.IssuesWritten(ctx), runs.named(), runs.handedOffIssues()) {
			if !settled[key] && !slices.Contains(own, key) {
				own = append(own, key)
			}
		}
		if len(own) == 0 && len(runs.unrested) == 0 && !runs.closedUnread(lingered) {
			return e.giveStarts(ctx, tx, runs, "")
		}
		if err := e.settleBeside(ctx, tx, runs, own, settled, lingered); err != nil {
			return err
		}
		for _, key := range own {
			settled[key] = true
			if err := e.giveStarts(ctx, tx, runs, key); err != nil {
				return err
			}
			if err := pastTheSinksHold(e.coreEvents.Settle(ctx, tx, key, "settle:"+key)); err != nil {
				return err
			}
			if err := e.changeAfterRunEnds(ctx, tx, runs, key); err != nil {
				return err
			}
		}
		if err := e.giveStarts(ctx, tx, runs, ""); err != nil {
			return err
		}
		for _, key := range own {
			if err := pastTheSinksHold(e.coreEvents.AgentAvailable(ctx, tx, key, "settle:"+key)); err != nil {
				return err
			}
		}
	}
}

// closedUnread says whether the fact closed the linger of a tree whose runs the settle has not read
// yet (lingered): the close writes no record of its own, so no issue the fact wrote names it.
func (runs *factRuns) closedUnread(lingered map[string]bool) bool {
	for tree := range runs.closed {
		if !lingered[tree] {
			return true
		}
	}
	return false
}

// settleBeside is the settle of what a fact leaves of the issues beside own, the issues the workflow
// core settles in this turn of the fact's settle, which the engine keeps because no core decides it
// yet (the tree's, p-pure-tree): it acts on no object of an issue among own or settled that the
// record holds, whose runs, retro, joins and agent waits are the core's.
//   - Each parent held before its retro of each tree that holds an issue among own, or an ancestor a
//     root stopped resting on in the fact (restEnded), has its retro started where nothing holds it
//     any longer, or is told the hold that holds it (StartHeldRetro), where it is no issue the core
//     settles in this fact: the core releases its own held retro (its settle's releaseHeldRetro).
//     The parent it releases is written, so the core settles its runs, agents and joins next.
//   - Each run of a member of a tree whose root among own lingers, or whose linger the fact closed,
//     ends where the end rule holds it over (settleRuns, the whole rule), where the member is no
//     issue the core settles in this fact. The runs of an issue among own, the linger clause among
//     their rule, are the workflow core's (its settle's endOverRuns, with State.MergeCannotLand).
//   - Each run of an issue among own that the record no longer holds ends (settleRuns): the core
//     loads no state of such an issue, so it settles none of its runs.
func (e *Engine) settleBeside(ctx context.Context, tx pgx.Tx, runs *factRuns, own []string, settled, lingered map[string]bool) error {
	isOwn := func(key string) bool { return settled[key] || slices.Contains(own, key) }
	unrested := runs.unrested
	runs.unrested = nil
	trees, err := e.treesOf(ctx, tx, slices.Concat(own, unrested))
	if err != nil {
		return err
	}
	for _, tree := range trees {
		members, err := e.store.TreeIssues(ctx, tx, tree)
		if err != nil {
			return err
		}
		for _, member := range members {
			if isOwn(member.Key) {
				continue
			}
			if _, err := e.StartHeldRetro(ctx, tx, member); err != nil {
				return err
			}
		}
	}
	var lingering, gone []string
	for _, key := range own {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		switch {
		case issue == nil:
			gone = append(gone, key)
		case issue.Key == issue.Tree && issue.Lingers() && !lingered[issue.Tree]:
			lingering = append(lingering, issue.Tree)
		}
	}
	for tree := range runs.closed {
		if !lingered[tree] && !slices.Contains(lingering, tree) {
			lingering = append(lingering, tree)
		}
	}
	slices.Sort(lingering)
	beside := gone
	for _, tree := range lingering {
		lingered[tree] = true
		members, err := e.store.TreeIssues(ctx, tx, tree)
		if err != nil {
			return err
		}
		for _, member := range members {
			if !isOwn(member.Key) && !slices.Contains(beside, member.Key) {
				beside = append(beside, member.Key)
			}
		}
	}
	return e.settleRuns(ctx, tx, runs, beside)
}

// treesOf is the tree of each issue of keys the record holds, once each, in the order of keys.
func (e *Engine) treesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	var trees []string
	for _, key := range keys {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if issue != nil && !slices.Contains(trees, issue.Tree) {
			trees = append(trees, issue.Tree)
		}
	}
	return trees, nil
}

// handedOffIssues is the issue of each start runs holds for the core, once each, in order.
func (runs *factRuns) handedOffIssues() []string {
	var issues []string
	for _, h := range runs.handOffs {
		if !slices.Contains(issues, h.issue) {
			issues = append(issues, h.issue)
		}
	}
	return issues
}

// handsOff says whether runs holds a start of issue for the workflow core.
func (runs *factRuns) handsOff(issue string) bool {
	return slices.ContainsFunc(runs.handOffs, func(h handOff) bool { return h.issue == issue })
}

// handsOffAt says whether runs holds a start of task of issue at place for the workflow core.
func (runs *factRuns) handsOffAt(issue, task string, place record.TaskPlace) bool {
	return slices.ContainsFunc(runs.handOffs, func(h handOff) bool { return h.issue == issue && h.task == task && h.place == place })
}

// giveStarts hands the workflow core each start runs holds of issue, of every issue for "", in the
// order the fact made them (CoreEvents.Start): the core decides each, owing it at once where its
// agent is free, else holding its one wait for that agent, whose carrier keeps the start whole on
// the record for the start after it. Before each, the core ends the issue's own runs that are over,
// the run of the start's place among them (settleStart), as the engine's own start did before it
// wrote its run (startStep): so the core decides the start on a state that holds no run, and owes no
// entry, the fact already left, which would otherwise stand as the start's own live start. The
// hand-off rides on ctx to the start the core owes at once (givenStartKey, StartHandedStep). A start
// that waits for its agent, and one the core made nothing of, which is no start any more, each log
// a line naming the step and its agent. A start of an issue the core holds for its plan's
// unrecorded needs is deferred to the version that ends the hold (endSinksHold) and logs its own line
// (sinksDeferredStartLine). Once it holds no start of an issue, the parts of its moves that read
// their starts run (afterStarts), in the order the fact held them, and a start one of them makes is
// given in turn.
func (e *Engine) giveStarts(ctx context.Context, tx pgx.Tx, runs *factRuns, issue string) error {
	for {
		i := slices.IndexFunc(runs.handOffs, func(h handOff) bool { return issue == "" || h.issue == issue })
		if i < 0 {
			at := slices.IndexFunc(runs.after, func(a afterStart) bool { return !runs.handsOff(a.issue) })
			if at < 0 {
				return nil
			}
			then := runs.after[at].then
			runs.after = slices.Delete(runs.after, at, at+1)
			if err := then(ctx, tx); err != nil {
				return err
			}
			continue
		}
		h := runs.handOffs[i]
		runs.handOffs = slices.Delete(runs.handOffs, i, i+1)
		if err := e.settleStart(ctx, tx, h.issue, h.task, h.place, 0, ""); err != nil {
			return err
		}
		key := fmt.Sprintf("start:%s:%s:%s/%d", h.issue, h.task, h.place.Kind, h.place.Position)
		answer, err := e.coreEvents.Start(context.WithValue(ctx, givenStartKey{}, h), tx, h.issue, key, h.task, h.place, h.begun.StartMovedBack,
			h.begun.StartReason, h.begun)
		args := []any{"issue", h.issue, "tree", h.tree, "task", h.task, "place", placeWords(h.place), "role", h.role, "agent", h.agents.name()}
		if errors.Is(err, corerun.ErrSubjectHeld) {
			// The issue is held for its plan's unrecorded needs, and the core steps none of
			// its work: the fact is applied and the task's move written, and the start is deferred,
			// never failed and never lost. The version that ends the hold starts each task that
			// then stands at a step with no run (endSinksHold). An agent's own call on such an
			// issue is refused before it writes anything (sinksHeldCall), so only another fact,
			// GitHub's, Dispatch's or the daemon's own, reaches here; failing it would have intake
			// give it up within the hour (intake's giveUpDue) and lose the merge, the review or the
			// close it carries.
			e.logOnCommit(ctx, sinksDeferredStartLine, args...)
			continue
		}
		if err != nil {
			return err
		}
		switch answer {
		case record.StartWaits:
			e.logOnCommit(ctx, "workflow: a step waits for its agent", args...)
		case record.StartNothing:
			e.logOnCommit(ctx, handedStartRefusedLine, args...)
		}
	}
}

// handedStartRefusedLine is the line giveStarts logs where the workflow core made nothing of a start
// handed to it: its task no longer stands at that step, or the core holds a wait of it there already,
// or owes its start there already. The guard's refusal is the one way a start the engine made can
// vanish, so it is never silent.
const handedStartRefusedLine = "workflow: the workflow core made nothing of a start handed to it"

// givenStartKey is the context key of the hand-off giveStarts gives the workflow core.
type givenStartKey struct{}

// SlotStartsAtSettle is each issue, once, whose start that waits for a slot the fact's settle wrote
// (startOrOwe): a start the workflow core owed at once for a start handed to it (giveStarts), the
// return out of awaiting_children's among them, or one the settle made itself. Admission's pass ran
// before the settle, so its line held no such start, and admission owes the pass that holds it
// (admit's Admission.SettleFact).
func SlotStartsAtSettle(ctx context.Context) []string {
	runs, _ := factRunsOf(ctx)
	if runs == nil {
		return nil
	}
	return runs.slotStarts
}

// noteSlotStart records issue in SlotStartsAtSettle where ctx's fact is settling: a start a handler
// wrote before the settle stands in the line of the pass that fact runs.
func noteSlotStart(ctx context.Context, issue string) {
	if runs, err := factRunsOf(ctx); err == nil && runs.settled && !slices.Contains(runs.slotStarts, issue) {
		runs.slotStarts = append(runs.slotStarts, issue)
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
// (settleBeside). A transaction no fact opened has no settle to read it in, and names
// nothing: the next admission pass of the held parent's project reads it again (admit's
// childrenWaits).
func (e *Engine) restEnded(ctx context.Context, ancestor string) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok && !slices.Contains(runs.unrested, ancestor) {
		runs.unrested = append(runs.unrested, ancestor)
	}
}

// settleStart has the workflow core end, before a start of task's step at place on issue, each of
// the issue's own runs that is over, the run of that place among them (CoreEvents.SettleStart): so
// the end of the run the issue leaves, or that its place held, comes before the start that follows
// them. key names the start, from the fact's own key and the place; the event spends no key.
func (e *Engine) settleStart(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace, entry int64, role string) error {
	key := fmt.Sprintf("settle_start:%s:%s:%s/%d", issue, task, place.Kind, place.Position)
	return pastTheSinksHold(e.coreEvents.SettleStart(ctx, tx, issue, key, task, place, entry, role))
}

// pastTheSinksHold is nil for the error of a core event the core refused because it holds the
// issue for its plan's unrecorded needs (corerun.ErrSubjectHeld, the core's Load): the
// hold's work is that the core steps nothing of such an issue, and nothing of these events is lost
// to it, since the record keeps what they carry and the next load reads it again — the runs the
// settle would end, the agents it would hand on, the pull request rows the fact wrote. The fact
// goes on, so a person's todo on a held root is taken and its hold stands (releaseHeldRoot). Every
// other error is answered. A start the engine handed the core is not read again from the record,
// so giveStarts defers it with a line of its own, and the version that ends the hold starts each
// task that then stands at a step with no run (endSinksHold).
func pastTheSinksHold(err error) error {
	if errors.Is(err, corerun.ErrSubjectHeld) {
		return nil
	}
	return err
}

// settleRuns ends each open run of keys that is over (runOver), with the end the fact named for it
// or stopped, for the issues the workflow core does not settle (settleBeside): the other members of
// a lingering or closed tree, and an issue the record no longer holds. It never reads the loaded
// issue's own runs, which the core ends (its endOverRuns, before a start through settleStart).
// It reads the whole end rule (runOver) and ends a run through endOpenRun (endStep or endOffWalk,
// which both write the end through endRun). Every run it can end has an open row: a start writes it,
// and the daemon's boot writes it for each run no start of this release counted (OpenUncountedRuns),
// before any fact applies. It ends each run whose end rule holds, so an issue may have several runs
// open at once, each ended on its own.
func (e *Engine) settleRuns(ctx context.Context, tx pgx.Tx, runs *factRuns, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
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
	stored, err := e.store.OpenRuns(ctx, tx, order)
	if err != nil {
		return err
	}
	// The plan of each run's own generation is read once for its issue and generation, for the end
	// rule (runOver) and the step the end is written for: nothing in the loop writes plan rows.
	plans := map[runGeneration]*record.StoredPlan{}
	for _, row := range stored {
		run := runAt{issue: row.Ref.Issue(), generation: row.Ref.Generation(), place: row.Ref.Place()}
		now, err := read(run.issue)
		if err != nil {
			return err
		}
		ranPlan, err := e.planOfRun(ctx, tx, plans, run)
		if err != nil {
			return err
		}
		ended, err := e.runOver(ctx, tx, runs, run, now, ranPlan, read)
		if err != nil {
			return err
		}
		if !ended {
			continue
		}
		if err := e.endOpenRun(ctx, tx, runs, row, now, ranPlan); err != nil {
			return err
		}
	}
	return nil
}

// runGeneration is the issue and generation of a run, whose plan the ends of runs read once.
type runGeneration struct {
	issue      string
	generation uint64
}

// planOfRun is the plan of run's issue at run's generation, read once into plans.
func (e *Engine) planOfRun(ctx context.Context, tx pgx.Tx, plans map[runGeneration]*record.StoredPlan, run runAt) (*record.StoredPlan, error) {
	key := runGeneration{run.issue, run.generation}
	if stored, ok := plans[key]; ok {
		return stored, nil
	}
	stored, err := e.store.Plan(ctx, tx, run.issue, run.generation)
	if err != nil {
		return nil, err
	}
	plans[key] = stored
	return stored, nil
}

// EndRun ends row, an open run of issue the workflow core's settle found over (the core's
// endOverRuns), with the end the fact named for it (nameEnd: a move of the table's, a stop's) and
// stopped where it named none (endOpenRun): the core decides that the run is over, and the engine
// writes its end as it writes every end of a run. In any phase of issue, the settle judges the
// start of its next change again once the core has settled it (changeAfterRunEnds), except for
// the run a stop ends through the core (endStoppedRun, stoppedRun): a stop's end judges no next
// change, since a next change started at the owner's stop would put the issue on a generation the
// owner's next version of it is not for.
func (e *Engine) EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, row record.Run) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	ranPlan, err := e.planOfRun(ctx, tx, map[runGeneration]*record.StoredPlan{}, runAt{issue: issue.Key, generation: row.Ref.Generation()})
	if err != nil {
		return err
	}
	if err := e.endOpenRun(ctx, tx, runs, row, &issue, ranPlan); err != nil {
		return err
	}
	if stopped, ok := ctx.Value(stoppedRunKey{}).(stoppedRun); !ok || stopped != (stoppedRun{issue: issue.Key, place: row.Ref.Place()}) {
		runs.endedRuns[issue.Key] = true
	}
	return nil
}

// stoppedRun is the issue and the place of the run a stop ends through the workflow core
// (endStoppedRun), whose end EndRun does not count as a run end that judges the next change.
type stoppedRun struct {
	issue string
	place record.StepPlace
}

// stoppedRunKey is the context key of the stoppedRun endStoppedRun names.
type stoppedRunKey struct{}

// changeAfterRunEnds judges again whether key's next change starts (startChangeIfDue) where the
// workflow core's settle of key, just over, ended a run of it (EndRun), in any phase: the next
// change of a reason that waits starts only once no run of the issue is open, of any generation,
// so the end of its last open run is the event that starts it. It asks
// startChangeIfDue alone and not the whole judge of the close (judgeClose): the end of a run
// changes no term of the close, and a second write of the stored wait in the fact would drop what
// a version says once, the end of a change (record.StoredWait.Ended) among it. startChangeIfDue
// reads the issue as the settle left it, and starts nothing where it is out of the workflow.
func (e *Engine) changeAfterRunEnds(ctx context.Context, tx pgx.Tx, runs *factRuns, key string) error {
	if !runs.endedRuns[key] {
		return nil
	}
	delete(runs.endedRuns, key)
	_, err := e.startChangeIfDue(ctx, tx, key)
	return err
}

// endStoppedRun ends the open run of step, the step s's task stands in, with the end the stop
// named for it (nameEnd), where the record holds one open. The stop of a task is the one end of a
// run of the loaded issue the workflow core's end rule cannot find: the core keeps no stopped state,
// so it reads a task the record holds stopped as held (workflowcore's line.go), and a held task
// stands in its step still, which its end rule keeps open (the core's runOver and stepStanding). So
// the stop names that place to the core as the place of a start does (settleStart): the core ends
// the run of that place, withdrawing, as run end, the step obligation of the task still owed for it
// (its endOverRuns), and the engine writes its end with the end the stop named (EndRun). An end the
// engine wrote behind the core would leave that obligation owed, and the core would read it as the
// live start of the task's start again at that place, which it then makes no second time (its
// awaitAgent). The route the agents slice deletes takes this with it.
func (e *Engine) endStoppedRun(ctx context.Context, tx pgx.Tx, s TaskScope, step standing) error {
	place := step.place.TaskPlace()
	ctx = context.WithValue(ctx, stoppedRunKey{}, stoppedRun{issue: s.issue.Key, place: place.StepPlace(s.taskID.String())})
	return e.settleStart(ctx, tx, s.issue.Key, s.taskID.String(), place, 0, "")
}

// endOpenRun ends row, an open run that is over, with the end the fact named for it or stopped
// (factRuns.endOf): of the step its run's own walk names at its place (endStep), else, where no step
// of that walk holds its place, as a run on no step of its walk (endOffWalk). now is its issue as it
// stands (nil for none), and ranPlan the plan of its issue at its generation.
func (e *Engine) endOpenRun(ctx context.Context, tx pgx.Tx, runs *factRuns, row record.Run, now *record.Issue, ranPlan *record.StoredPlan) error {
	place := row.Ref.Place()
	run := runAt{issue: row.Ref.Issue(), generation: row.Ref.Generation(), place: place}
	stood := record.Issue{Key: run.issue}
	if now != nil {
		stood = *now
	}
	// The run's own walk, at its generation, names the phase its place is the step of, so the end
	// is written for the step of that run's plan, whichever run the issue stands in now: the walk of
	// the run's task, read on its scope (scopeOrNoPlan), and the phase of the run's place on it
	// (phaseAt), which the end's site names.
	stood.Generation = run.generation
	ran, onPlan := scopeOrNoPlan(stood, ranPlan, place.Task)
	var ranAt phase.Phase
	var onWalk bool
	if onPlan {
		ranAt, onWalk = phaseAt(ran.walk, place)
	}
	if !onWalk {
		return e.endOffWalk(ctx, tx, row, runs.endOf(run))
	}
	return e.endStep(ctx, tx, row, ran.issue, ran.walk, placeNamed(place.TaskPlace(), ranAt), runs.endOf(run))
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
// for none), and read how its tree's root is read. A run is over when its issue has no record, or
// the task of its run stands at another place on the walk of its run or in another generation
// (standingStep, on the task's scope, scopeOrNoPlan, which a task its plan no longer holds has none
// of, and which a task its plan holds stands in no step of); or when its tree's root lingers, unless
// it is a merge that can still land in that linger (mergeCanLand, whose closed lingers runs holds).
// One run is none of these whatever the issue's standing: the retro of a run whose retro after the
// close is open (record.RunRetro.Open), which runs after the issue left its phases, at the run it is
// of, while the tree lingers, and ends by its report, its bound or a todo, each of which ends the
// record first. The record is read only where the rule of the standing answers over. The workflow
// core holds the same rule for the issues it settles (its runOver and settleStart, the linger clause
// among them, with State.MergeCannotLand); this one reads the issues it does not (settleRuns) and
// the boot's uncounted runs (uncountedRunOpen). An issue the record no longer holds has no state the
// core could settle, so its runs are over here.
func (e *Engine) runOver(ctx context.Context, tx pgx.Tx, runs *factRuns, run runAt, now *record.Issue, stored *record.StoredPlan,
	read issueReader) (bool, error) {
	if now == nil {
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
	over, err := e.runOver(ctx, tx, runs, run, &issue, s.plan, read)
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
