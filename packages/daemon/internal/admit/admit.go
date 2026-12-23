// Package admit owns root admission slots and the Dispatch-rank waiting line.
package admit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Admission assigns root issues and orphans to the configured number of architect slots.
// All work occurs in the transaction supplied by intake or daemon boot reconciliation.
type Admission struct {
	store             record.Store
	engine            *workflow.Engine
	cap               int
	project           string
	log               *slog.Logger
	now               func() time.Time
	rank              rankReads
	experiments       []config.Experiment
	stalledTreeNotice time.Duration

	mu                             sync.Mutex
	pending                        map[string]heldSummary
	stamps                         uint64
	target                         int64
	holds                          uint64
	catchingUp                     map[string]struct{}
	catchUpReleases, catchUpPassed uint64

	owed, paid  uint64
	owedByWrite uint64
	lastPass    PassReport
	unsettled   PassReport
	owedTimer   OwedPassTimer

	retroHeldReads map[string]retroHeldRead
	retroHeldPass  uint64

	waitsLogged map[string][]string
	waitsPass   uint64

	openCapabilities func() []string

	unclassifiedLogged map[string]uint64

	workerSilence    time.Duration
	workerBackground time.Duration

	releasedWakes func(ctx context.Context, tx pgx.Tx, claims []supervise.Claim) ([]workflow.ReleasedWake, error)

	p0Configured *int

	signalRead func(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error)
	flow       flowConfig

	lingerWake func(pass uint64, deadline time.Time)
	passes     atomic.Uint64
}

type operation struct {
	*Admission
	fact factRun
	last *passJudgement
}

// UseLingerWake registers wake, which the end of every admission pass that judges the block
// (queueAdmissionBlock, with the state events on) tells the next moment that block can change with
// no write: the earliest linger deadline after the pass's clock among the records the block reads,
// or the zero time where none lies ahead. It is told once the pass's transaction has committed,
// with the pass's number, counted up as the passes run, which passes take one at a time under the
// fact lock, so wake can drop an older pass's report that a commit hook running late makes after
// a newer one's. The daemon's one timer for it runs an admission pass at that deadline
// (internal/daemon's wakeAtLingerDeadlines), so the block's change is published then. It is a
// setter for the reason UseExperiments is.
func (a *Admission) UseLingerWake(wake func(pass uint64, deadline time.Time)) {
	a.lingerWake = wake
}

// ReportCapabilities registers open, whose answer every tick controller notice carries as its
// openCapabilities: the daemon's report of the deployment capabilities with no decision, so the
// controller's periodic turn names each gap in the day's report. No other wake carries it.
func (a *Admission) ReportCapabilities(open func() []string) {
	a.openCapabilities = open
}

// UseReleasedWakes registers read, the daemon's read of the wakes of its released pods that have
// not reached the woken role's first turn, through the transaction it is handed: what the
// stranded judgement reads a released claim by (workflow.Stranded), which the tick's slots
// reading counts a holder `stopped` by, as `legion state` does (internal/daemon's
// strandedReleaseWakes reads both). claims are the project's stopped claims, which say whether
// any is released at all. It is a setter rather than a parameter of New for the reason
// ReportCapabilities is, and an admission given none judges no released claim stranded.
func (a *Admission) UseReleasedWakes(read func(ctx context.Context, tx pgx.Tx, claims []supervise.Claim) ([]workflow.ReleasedWake, error)) {
	a.releasedWakes = read
}

// UseExperiments registers the project's declared experiments
// (config.Project.ExperimentsDeclared), each of which is drawn for the units this admission
// records (drawExperiments). Every project the loader reads declares the memory experiment, at
// mode off where the file writes no `memory` block, and a draw of an experiment at mode off
// records its unit at no variant, so such a project has one answer recorded for each tree it
// opens. The empty list, which draws nothing at all, is a caller that declared no experiment at
// all: a test that builds one by hand. It is a setter rather than a parameter of New because
// every test that admits anything builds an admission, and most of them declare no experiment.
func (a *Admission) UseExperiments(experiments []config.Experiment) {
	a.experiments = experiments
}

// UseStalledTreeNotice registers how long a tree of this project may be quiet before the
// admission pass tells the project's controller that it has stopped (`stalled_tree_notice_hours`,
// config.Config.StalledTreeNotice, tellStalledTrees). It is a setter rather than a parameter of
// New because every test that admits anything builds an admission, and the stall rule is no part
// of what most of them are about. A bound of zero or less is no bound and
// tells nobody, which is what such a test leaves.
func (a *Admission) UseStalledTreeNotice(bound time.Duration) {
	a.stalledTreeNotice = bound
}

// UseWorkerSilence registers the two bounds a phase worker's quiet is read against, which every
// tick controller notice derives its silent list from (silentWorkers): silence for a worker
// whose last step is old, background for a worker whose own report of background work is. It
// is a setter rather than a parameter of New for the reason UseExperiments and ReportCapabilities
// are: every test that admits anything builds an admission, and none of them configures a bound.
func (a *Admission) UseWorkerSilence(silence, background time.Duration) {
	a.workerSilence = silence
	a.workerBackground = background
}

// UseClock sets the clock this admission's passes read the time from: the slot a promotion
// grants (record.Slot.AdmittedAt), the mark of a release for a wait (releaseSlotsForWaits), the
// movement a promotion marks, the rows it queues, every judgement of the line made at a moment
// and every bound it reads. The daemon registers its one clock, the workflow engine's own
// (workflow.Config.Clock) and the state's read (internal/daemon's source.State), so the
// architect-stalled arms the state serves are judged at the instant the rest of the state is read
// at. Without it the admission reads the wall clock, as every test that builds one by hand leaves
// it.
func (a *Admission) UseClock(clock func() time.Time) {
	a.now = clock
}

// UseP0Bound registers legion.yaml's P0 bound (`admission_p0_bound`, config.Config.AdmissionP0Bound),
// nil where the file gives none: the bound every pass admits under while no value set while the
// daemon runs stands (p0BoundAt). It is a setter rather than a parameter of New for the reason
// UseWorkerSilence is: every test that admits anything builds an admission, and most of them
// configure no bound.
func (a *Admission) UseP0Bound(configured *int) {
	a.p0Configured = configured
}

func (a *Admission) p0BoundAt(ctx context.Context, tx pgx.Tx) (*int, error) {
	standing, found, err := store.P0BoundTx(ctx, tx, a.project)
	if err != nil {
		return nil, err
	}
	return store.EffectiveP0Bound(a.p0Configured, standing, found), nil
}

func (a *Admission) recordP0BoundChange(ctx context.Context, tx pgx.Tx, change store.P0BoundChange) error {
	before, err := a.p0BoundAt(ctx, tx)
	if err != nil {
		return err
	}
	change.Project = a.project
	recorded, err := store.RecordP0BoundChangeTx(ctx, tx, change)
	if err != nil {
		return err
	}
	after := store.EffectiveP0Bound(a.p0Configured, recorded, true)
	a.logOnCommit(ctx, "admission: the P0 bound changed", "change", recorded.ID, "mode", string(recorded.Mode),
		"by", string(change.By.Kind), "by_session", change.By.Session, "reason", change.Reason,
		"p0_bound_before", boundWords(before), "p0_bound", boundWords(after), "p0_bound_configured", boundWords(a.p0Configured))
	return nil
}

// The lines of the starts of P0 issues outside the cap: each such start (P0StartLine), and each
// issue that would start outside the cap held at the P0 bound (P0BoundRefusalLine), each with the
// P0 holders, the other holders, the cap and the bound (boundWords).
const (
	P0StartLine        = "admission starts a P0 issue outside the cap"
	P0BoundRefusalLine = "admission holds a P0 issue at the P0 bound"
)

func boundWords(bound *int) any {
	if bound == nil {
		return "none"
	}
	return *bound
}

var _ intake.Handler = (*Admission)(nil)

// New creates an admission handler for one Dispatch project. engine is the workflow's own, shared
// with intake's other handler: reenterStrandedChildren calls its exported ReenterChild rather than
// keeping a second copy of re-entry and gate-open behavior. The pass judges by the engine's slot
// rule (workflow.Engine.SlotRule), the one its transitions and the slot mark of each start read,
// so the two never judge one record by two rules: the facts every pass reads carry it
// (record.ReadLineFactsUnder, lineFacts), so the line, the waits, the held words, the release and
// the grant all answer under it.
func New(store record.Store, engine *workflow.Engine, cap int, project string, log *slog.Logger) *Admission {
	if log == nil {
		log = slog.Default()
	}
	return &Admission{store: store, engine: engine, cap: cap, project: project, log: log, now: time.Now,
		pending: make(map[string]heldSummary), unclassifiedLogged: make(map[string]uint64), retroHeldReads: make(map[string]retroHeldRead),
		waitsLogged: make(map[string][]string)}
}

// Apply records root and orphan todo observations of issues handed to Legion and every newer
// observation of a recorded issue, queues the todo of an unrecorded root in triage whose legion
// label a person set (queuePersonHandover) and wakes the controller for one whose label a session
// set (a controller notice, not a record), and promotes the waiting line while capacity remains,
// releasing the slot of every issue that no longer needs one on the way (promoteHolds) and waking
// the controller when a slot it released is still free after that (wakeForFreeSlot), in the pass
// the pass rule below gives each fact, its own or the owed pass (intake.OwedPass). The workflow
// handler runs first: it records every live-tree child, leaving admission to record only a
// still-unrecorded root or orphan. A release's adoption of children it cannot adopt
// (adoptChildren) is the one fact admission refuses. A Dispatch issue fact's Reread is written
// first (applyReread), before anything of the fact itself is recorded or promoted. The entry
// sweep (intake.EntrySweep) promotes nothing: it converges the phase entries and does no more
// (convergeEntries). The linger deadline (intake.LingerDeadline) does nothing at all but end its
// pass. Every fact, those two included, ends at endPass: the project's admission block, judged
// where the block rule below has it and written where it moved, the owed todo wake and the
// free-slot wake of a pass that ran, and the tick's own wake, all from one judgement of the
// project after the fact's last write.
//
// The pass rule, which every other comment of this package refers to. A fact the rule gives a
// pass only because its transaction wrote a record admission reads (record.RecordsWritten), or
// because a catch-up release stands that no pass past the pause has seen (catchUpPassOwed), owes
// that pass and runs none (oweWritten): its commit raises the owed count (endFact), and
// intake.OwedPass, which the daemon's timer applies once a pass is owed and the rest since the
// last pass has passed, runs the pass, the block judged with it as the block rule below has it
// (applyOwedPass). A catch-up release owes its pass by itself (ReleaseCatchUp), and so does a tree
// cleanup's confirmation, which commits outside any fact (TreeCleanupConfirmed). A task
// confirmation owes a pass because the supervisor wrote its confirmation outside the fact
// (applyFact).
// These facts run the pass in their own transaction whatever they wrote: the Dispatch consumer's position, whether
// or not it releases a hold (release), the controller tick, a signal's deadline, a change of the
// P0 bound and the facts passFact names. These run it in their own transaction where they wrote a
// record (promoteWritten): a hand-over, a merge read's answer, and a Dispatch issue fact whose
// observation sets, changes or removes its issue's parent, re-reads a root's Dispatch chain, or
// first records a child under a live tree (applyFact). That pass adopts queued roots into a live
// tree (adoptQueuedRoots), and a later event can move the parent back before an owed pass would
// run. Every committed pass, timed, synchronous or listing, pays the owed count it read when it
// began (beginPass, passed), so a pass owed before it began is not owed after it. Any other fact
// that wrote nothing runs none and owes none.
//
// The block rule, which endPass and queueAdmissionBlock refer to. A fact judges the admission
// block where it took a pass's read or a judgement of the line (last, which every pass that runs
// past the project's pause records, the owed pass's among them: judged, and convergeEntries for
// the entry sweep's read, so the sweep judges the block through its read), where it ran a pass of
// its own, which the project's pause stopped, and either its transaction wrote a record admission
// reads (record.RecordsWritten) or the pass pays the owe of a fact that wrote one (paysWrite), and
// where it exists to judge the block whatever it wrote: the controller tick and the linger
// deadline. A fact that wrote such a record and ran no pass owes the judgement with the pass (the
// pass that pays the owe judges it, whether or not the pause stops that pass), so it reads nothing
// of the project (finalJudgement) under the barrier every fact holds exclusive (treelock). Any
// other fact took neither and wrote no record the block reads, so judging it would cost that read
// for a block no write of its own moved. So neither an owed pass that runs no pass nor a pass the
// pause stops that pays only the owes of facts that wrote nothing judges the block.
// A sweep the project's pause stops reads nothing, and owes the judgement where it wrote. What moves the
// block with no such write is judged too: the tick reads the rows whose writers keep no mark
// (record.RecordsWritten), and so does the sweep's read where it runs, and the linger deadline
// reads the clock a linger runs out against (queueAdmissionBlock).
func (a *Admission) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	op := &operation{Admission: a, fact: startFact(fact, a.now())}
	ctx = context.WithValue(ctx, factReadsKey{}, new(int))
	if read, ok := fact.(intake.RankDecisionRead); ok {
		matched, err := op.applyRankRead(ctx, tx, read)
		if err != nil || !matched {
			return intake.Result{}, err
		}
	} else if err := op.observeRankFact(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	released, refusal, err := op.applyFact(ctx, tx, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if record.TakeFlowOpportunity(ctx) && op.fact.pass == nil && refusal == nil {
		_, more, err := op.promoteWritten(ctx, tx)
		if err != nil {
			return intake.Result{}, err
		}
		released = append(released, more...)
	}
	block := op.last != nil || len(record.FlowEntriesWritten(ctx)) != 0
	switch fact.(type) {
	case intake.ControllerTick, intake.LingerDeadline:
		block = true
	}
	if run := op.fact.pass; run != nil && run.paysWrite {
		block = true
	}
	if !block && record.RecordsWritten(ctx) {
		if op.fact.pass != nil {
			block = true
		} else {
			op.fact.owes, op.fact.wrote = true, true
		}
	}
	_, tick := fact.(intake.ControllerTick)
	if err := op.endPass(ctx, tx, released, tick, block); err != nil {
		return intake.Result{}, err
	}
	op.endFact(ctx)
	return intake.Result{Refusal: refusal}, nil
}

func (a *operation) endPass(ctx context.Context, tx pgx.Tx, released []string, tick, block bool) error {
	var judged *passJudgement
	final := func() (*passJudgement, error) {
		if judged != nil {
			return judged, nil
		}
		var err error
		judged, err = a.finalJudgement(ctx, tx)
		return judged, err
	}
	if block {
		if err := a.queueAdmissionBlock(ctx, tx, final); err != nil {
			return err
		}
	}
	if err := a.wakeForOwedTodo(ctx, tx, final); err != nil {
		return err
	}
	if err := a.wakeForFreeSlot(ctx, tx, released, final); err != nil {
		return err
	}
	if tick {
		if err := a.tickWake(ctx, tx, final); err != nil {
			return err
		}
	}
	if run := a.fact.pass; run != nil && run.admitted > 0 && judged != nil && (!judged.judgedFacts.RankCurrent || judged.judgedFacts.RankRefresh) {
		a.askRank(ctx, rankAskOf(a.project, judged))
	}
	return nil
}

func (a *Admission) queueAdmissionBlock(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) error {
	if !a.store.StatePublished() {
		return nil
	}
	judged, err := final()
	if err != nil {
		return err
	}
	block := judged.admission(a.cap).Block
	block.FlowEntries = record.FlowEntriesWritten(ctx)
	if _, err := a.store.QueueAdmissionBlock(ctx, tx, a.project, block); err != nil {
		return err
	}
	if a.lingerWake != nil {
		pass, deadline := a.passes.Add(1), record.NextLingerEnd(judged.issues, judged.judgedFacts.Roots, judged.judgedFacts.Now)
		afterCommit(ctx, func() { a.lingerWake(pass, deadline) })
	}
	return nil
}

func afterCommit(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, fn)
	} else {
		fn()
	}
}

func (a *Admission) tickWake(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) error {
	read, err := a.tickRead(ctx, tx, final)
	if err != nil {
		return err
	}
	if read.slots == nil {
		unread := read.unread
		pg.OnCommit(ctx, func() { a.log.Warn("admission: slots reading failed", "error", unread) })
	} else {
		reading := *read.slots
		pg.OnCommit(ctx, func() { a.log.Info("admission: slots reading", "slots", reading) })
	}
	_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.TickNotice, Held: read.held,
		Blocked: read.blocked, Silent: read.silent, StalledMerges: read.stalledMerges, Slots: read.slots}, a.project, a.now())
	return err
}

// OpenFact and SettleFact are the engine's (intake.Settler): admission writes issues through it —
// a re-admission's new generation, a promotion's starts — so the runs those writes end are settled
// whichever of the two a fact applies through, once. Every admission holds an engine (New).
// OpenFact also opens the pass the fact owes this admission (factDebt), afresh for each fact,
// whatever debt ctx carries: a fact joined inside another, and each fact kept for a pull request
// and replayed from the ctx of the fact that recorded it, owes its own.
func (a *Admission) OpenFact(ctx context.Context) context.Context {
	return context.WithValue(a.engine.OpenFact(ctx), factDebtKey{a}, &factDebt{})
}

// SettleFact also restores a slot the workflow owes after settling, before its start is claimable,
// then adds the pass a start the settle wrote waits for to the fact's debt (oweSettledStarts), and
// last registers that debt's one owe (settleDebt).
func (a *Admission) SettleFact(ctx context.Context, tx pgx.Tx) error {
	if err := a.engine.SettleFact(ctx, tx); err != nil {
		return err
	}
	if err := a.restoreSettledSlots(ctx, tx); err != nil {
		return err
	}
	if err := a.oweSettledStarts(ctx, tx); err != nil {
		return err
	}
	a.settleDebt(ctx, tx)
	return nil
}

func (a *Admission) restoreSettledSlots(ctx context.Context, tx pgx.Tx) error {
	if !workflow.SlotOwedInFact(ctx) {
		return nil
	}
	if _, paused, err := a.readStallFloor(ctx, tx); err != nil || paused {
		return err
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return err
	}
	var moves passMoves
	if _, err := a.restoreOwedSlots(ctx, tx, read.issues, read.slots, read.facts, &moves); err != nil {
		return err
	}
	a.logPassMoves(ctx, &moves)
	return nil
}

func (a *Admission) oweSettledStarts(ctx context.Context, tx pgx.Tx) error {
	started := workflow.SlotStartsAtSettle(ctx)
	if len(started) == 0 {
		return nil
	}
	if _, ok := ctx.Value(factDebtKey{a}).(*factDebt); !ok {
		return nil
	}
	slots, err := a.store.Slots(ctx, tx)
	if err != nil {
		return err
	}
	for _, key := range started {
		if !slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key }) {
			a.addDebt(ctx, true)
			return nil
		}
	}
	return nil
}

func (a *operation) applyFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) ([]string, *intake.Refusal, error) {
	if owed, ok := fact.(intake.OwedPass); ok {
		released, err := a.applyOwedPass(ctx, tx, owed)
		return released, nil, err
	}
	if adoption, ok := fact.(intake.ChildAdoption); ok {
		return a.adoptChildren(ctx, tx, adoption)
	}
	if position, ok := fact.(intake.DispatchConsumerPosition); ok {
		released, err := a.release(ctx, tx, position)
		return released, nil, err
	}
	if _, ok := fact.(intake.EntrySweep); ok {
		return nil, nil, a.convergeEntries(ctx, tx)
	}
	if _, ok := fact.(intake.LingerDeadline); ok {
		return nil, nil, nil
	}
	if _, ok := fact.(intake.ControllerTick); ok {
		_, returned, err := a.promoteHolds(ctx, tx, true, signals.PassTick)
		return returned, nil, err
	}
	if handover, ok := fact.(intake.Handover); ok {
		if err := a.consumeHandover(ctx, tx, handover); err != nil {
			return nil, nil, err
		}
		_, returned, err := a.promoteWritten(ctx, tx)
		return returned, nil, err
	}
	if changed, ok := fact.(intake.FlowHoldsChanged); ok {
		return a.changeFlowHolds(ctx, tx, changed)
	}
	if changed, ok := fact.(intake.P0BoundChanged); ok {
		if err := a.recordP0BoundChange(ctx, tx, changed.Change); err != nil {
			return nil, nil, err
		}
		_, returned, err := a.promote(ctx, tx)
		return returned, nil, err
	}

	if read, ok := fact.(intake.MergeRead); ok {
		if err := a.applyMergeRead(ctx, tx, read); err != nil {
			return nil, nil, err
		}
		_, returned, err := a.promoteWritten(ctx, tx)
		return returned, nil, err
	}
	observation, ok := fact.(intake.DispatchIssue)
	if !ok {
		switch fact.(type) {
		case intake.SignalDeadline, intake.FlowDeadline:
			_, returned, err := a.promoteHolds(ctx, tx, true, signals.PassDeadline)
			return returned, nil, err
		}
		if passFact(fact) {
			_, returned, err := a.promote(ctx, tx)
			return returned, nil, err
		}
		if _, confirmed := fact.(intake.TaskConfirmed); confirmed {
			a.fact.owes = true
			return nil, nil, nil
		}
		a.oweWritten(ctx)
		return nil, nil, nil
	}
	if err := a.applyReread(ctx, tx, observation.Reread); err != nil {
		return nil, nil, err
	}

	stored, err := a.store.Issue(ctx, tx, observation.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("read admission issue %s: %w", observation.Key, err)
	}
	if observation, err = workflow.SettleRetainedRepository(observation, stored); err != nil {
		return nil, nil, err
	}
	reparents := len(observation.Reread) > 0 || workflow.DispatchParentChangedInFact(ctx)
	if stored != nil {
		reparents = reparents || !stored.Outdates(record.EventSeq, observation.Seq) && !sameParent(stored.Parent, record.ParentOf(observation.Parent))
		if err := a.applyObservation(ctx, tx, *stored, observation); err != nil {
			return nil, nil, err
		}
		return a.issuePass(ctx, tx, reparents)
	}
	if observation.OutdatedBy != 0 {
		return a.issuePass(ctx, tx, reparents)
	}
	handed := observation.HandedOver
	if observation.LabelledTriageRoot() {
		if observation.LabelSetByPerson() {
			if err := a.queuePersonHandover(ctx, tx, observation.Key, "triage", "event"); err != nil {
				return nil, nil, err
			}
		} else if err := a.enqueue(ctx, tx, observation.Key, record.ControllerNotice{Kind: record.TriageNotice}, a.now()); err != nil {
			return nil, nil, err
		}
	}
	switch {
	case observation.Status != "todo":
		a.refreshHeldSummary(observation)
		return a.issuePass(ctx, tx, reparents)
	case !handed:
		a.log.Debug("admission: not handed to Legion", "issue", observation.Key, "label", dispatch.LegionLabel)
		a.refreshHeldSummary(observation)
		now := a.now()
		if !reparents {
			a.fact.owes, a.fact.wrote = true, record.RecordsWritten(ctx)
			return nil, nil, a.holdTodoWake(ctx, tx, observation.Key, now)
		}
		_, released, err := a.promoteWritten(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		judged, err := a.finalJudgement(ctx, tx)
		if err != nil || !a.slotFree(judged) {
			return released, nil, err
		}
		_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.TodoNotice}, observation.Key, now.Add(todoWakeDelay))
		return released, nil, err
	}
	a.mu.Lock()
	hold, held := a.pending[observation.Key]
	a.mu.Unlock()
	if held && observation.Seq <= hold.summary.Seq {
		return a.issuePass(ctx, tx, reparents)
	}
	if err := a.putNewRoot(ctx, tx, observation, true); err != nil {
		return nil, nil, err
	}
	return a.issuePass(ctx, tx, reparents || observation.Parent != "")
}

func (a *operation) issuePass(ctx context.Context, tx pgx.Tx, reparents bool) ([]string, *intake.Refusal, error) {
	if !reparents {
		a.oweWritten(ctx)
		return nil, nil, nil
	}
	_, released, err := a.promoteWritten(ctx, tx)
	return released, nil, err
}

func (a *operation) oweWritten(ctx context.Context) {
	if record.RecordsWritten(ctx) {
		a.fact.owes, a.fact.wrote = true, true
	} else if a.catchUpPassOwed() {
		a.fact.owes = true
	}
}

func (a *operation) promoteWritten(ctx context.Context, tx pgx.Tx) (int, []string, error) {
	if !record.RecordsWritten(ctx) {
		a.oweWritten(ctx)
		return 0, nil, nil
	}
	return a.promote(ctx, tx)
}

func (a *Admission) catchUpPassOwed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.catchUpReleases > a.catchUpPassed
}

func (a *Admission) passCatchUpReleases(ctx context.Context) {
	a.mu.Lock()
	seen := a.catchUpReleases
	a.mu.Unlock()
	pg.OnCommit(ctx, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.catchUpPassed = max(a.catchUpPassed, seen)
	})
}

func passFact(fact intake.Fact) bool {
	switch fact.(type) {
	case intake.ProjectResumed, intake.CatchUpApplied, intake.DaemonBooted,
		intake.ProjectUpdated, intake.RankDecisionRead, intake.RankExpired:
		return true
	}
	return false
}

func (a *Admission) applyReread(ctx context.Context, tx pgx.Tx, reread map[string][]string) error {
	for _, key := range slices.Sorted(maps.Keys(reread)) {
		stored, err := a.store.Issue(ctx, tx, key)
		if err != nil {
			return fmt.Errorf("read admission issue %s: %w", key, err)
		}
		if stored == nil || stored.Status != "todo" || !claim.IsTreeRoot(stored.Key, stored.Tree) {
			continue
		}
		ancestry, err := a.engine.Ancestry(ctx, tx, *stored, reread[key])
		if err != nil {
			return fmt.Errorf("read whether %s ran as a tree of its own: %w", key, err)
		}
		if slices.Equal(stored.Ancestry, ancestry) {
			continue
		}
		stored.Ancestry = ancestry
		if err := a.engine.WriteIssue(ctx, tx, *stored); err != nil {
			return fmt.Errorf("record the Dispatch chain of %s: %w", key, err)
		}
	}
	return nil
}

func (a *Admission) wakeForFreeSlot(ctx context.Context, tx pgx.Tx, released []string, final func() (*passJudgement, error)) error {
	if len(released) == 0 {
		return nil
	}
	judged, err := final()
	if err != nil || !a.slotFree(judged) {
		return err
	}
	_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.SlotFreeNotice}, released[0], a.now())
	return err
}

const todoWakeDelay = 30 * time.Second

func (a *Admission) slotFree(judged *passJudgement) bool {
	if a.cap <= 0 {
		return false
	}
	issues, facts := judged.issues, judged.judgedFacts
	own := record.OwnSlots(issues, judged.slots)
	rule := facts.Rule.OrMain()
	held := record.HoldersOf(issues, own)
	taking := 0
	for _, candidate := range judged.line {
		if len(blockers.LineWaitsOn(judged.rows, candidate)) > 0 || candidate.WaitingOn != "" || !slotFor(candidate, facts) ||
			rule.StartsOutsideCap(candidate.Issue) {
			continue
		}
		taking++
	}
	return rule.CapCounted(held)+taking < a.cap
}

func (a *Admission) wakeController(ctx context.Context, tx pgx.Tx, notice record.ControllerNotice, issue string, dueAt time.Time) (bool, error) {
	session, err := a.store.ControllerSession(ctx, tx, a.project)
	if err != nil || session == "" {
		return false, err
	}
	of, from, named := "", claim.Role(""), claim.Token("")
	if record.NoticePerClaim(notice.Kind) {
		of, from, named = issue, notice.Role, notice.Claim
	}
	pending, err := a.store.ControllerNoticePending(ctx, tx, a.project, notice.Kind, of, from, named)
	if err != nil || pending {
		return false, err
	}
	if notice.Kind == record.TickNotice && a.openCapabilities != nil {
		notice.OpenCapabilities = a.openCapabilities()
	}
	if err := a.enqueue(ctx, tx, issue, notice, dueAt); err != nil {
		return false, err
	}
	return true, nil
}

// TellController queues notice on issue in the caller's transaction, for a caller outside any
// fact: the supervisor, whose machine decides inside its own lock (supervise's
// Deps.ProviderErrorRunReached, wired in internal/daemon, which opens the transaction). It is
// wakeController and nothing else: a controller that is not registered is told nothing, and a
// notice the same wake already waits to send stops this one, so a run of the same cause on the
// same claim is one wake and another claim's run is a wake of its own (record.NoticePerClaim).
func (a *Admission) TellController(ctx context.Context, tx pgx.Tx, notice record.ControllerNotice, issue string) error {
	_, err := a.wakeController(ctx, tx, notice, issue, a.now())
	return err
}

func (a *Admission) queuePersonHandover(ctx context.Context, tx pgx.Tx, key, observedStatus, source string) error {
	pending, err := a.store.PersonHandoverPending(ctx, tx, key)
	if err != nil || pending {
		return err
	}
	if err := a.enqueue(ctx, tx, key, record.PersonHandoverStatusWrite("todo", observedStatus), a.now()); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { a.log.Info("admission: queued a person's handover", "issue", key, "source", source) })
	return nil
}

type tickReading struct {
	held          []record.HeldIssue
	blocked       []record.BlockedIssue
	silent        []record.SilentIssue
	stalledMerges []record.StalledMerge
	slots         *record.SlotsReading
	unread        error
}

func (a *Admission) tickRead(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) (tickReading, error) {
	judged, err := final()
	if err != nil {
		return tickReading{}, err
	}
	silent, err := a.silentWorkers(ctx, tx, judged.issues, judged.facts)
	if err != nil {
		return tickReading{}, err
	}
	stalled, err := a.stalledMerges(ctx, tx, judged.issues)
	if err != nil {
		return tickReading{}, err
	}
	block := judged.admission(a.cap).Block
	a.logUnclassified(block.Held, judged.issues)
	read := tickReading{held: block.Held, blocked: block.Blocked, silent: silent, stalledMerges: stalled}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return tickReading{}, fmt.Errorf("open the savepoint the slots reading is read under: %w", err)
	}
	reading, err := a.slotsReading(ctx, savepoint, blockers.SlotsInputs{Cap: a.cap, Issues: judged.issues,
		Slots: judged.slots, Rows: judged.rows, Facts: judged.judgedFacts,
		Line: judged.line, Blocked: block.Blocked})
	if err != nil {
		if ended := savepoint.Rollback(ctx); ended != nil {
			return tickReading{}, errors.Join(err, fmt.Errorf("roll back the savepoint of the slots reading that failed: %w", ended))
		}
		read.unread = err
		return read, nil
	}
	if err := savepoint.Commit(ctx); err != nil {
		return tickReading{}, fmt.Errorf("release the savepoint of the slots reading: %w", err)
	}
	read.slots = &reading
	return read, nil
}

func (a *Admission) slotsReading(ctx context.Context, tx pgx.Tx, in blockers.SlotsInputs) (record.SlotsReading, error) {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return record.SlotsReading{}, err
	}
	if in.Claims, err = a.store.HolderClaims(ctx, tx, project, a.project); err != nil {
		return record.SlotsReading{}, err
	}
	if in.Stranded, err = a.strandedClaims(ctx, tx, project, in.Claims); err != nil {
		return record.SlotsReading{}, err
	}
	reading, _ := blockers.SlotsReading(in)
	return reading, nil
}

func (a *Admission) strandedClaims(ctx context.Context, tx pgx.Tx, project string, claims []record.HolderClaim) ([]supervise.Claim, error) {
	stopped := make([]supervise.Claim, 0, len(claims))
	for _, held := range claims {
		if supervise.IsGone(held.State) {
			stopped = append(stopped, supervise.Claim{Token: held.Token, Project: project, Tree: held.Tree, Issue: held.Issue,
				Role: held.Role, State: held.State, SuspendedBy: held.SuspendedBy})
		}
	}
	if len(stopped) == 0 {
		return nil, nil
	}
	var wakes []workflow.ReleasedWake
	if a.releasedWakes != nil {
		var err error
		if wakes, err = a.releasedWakes(ctx, tx, stopped); err != nil {
			return nil, err
		}
	}
	return workflow.Stranded(ctx, tx, a.store, a.project, a.engine.GatedSteps(), stopped, wakes, a.now())
}

func (a *Admission) logUnclassified(rows []record.HeldIssue, issues []record.Issue) {
	var byKey map[string]record.Issue
	for _, row := range rows {
		if row.Reason != record.HeldUnclassified {
			continue
		}
		if byKey == nil {
			byKey = make(map[string]record.Issue, len(issues))
			for _, issue := range issues {
				byKey[issue.Key] = issue
			}
		}
		issue := byKey[row.Issue]
		a.mu.Lock()
		logged, seen := a.unclassifiedLogged[row.Issue]
		if !seen || logged != issue.Generation {
			a.unclassifiedLogged[row.Issue] = issue.Generation
		}
		a.mu.Unlock()
		if seen && logged == issue.Generation {
			continue
		}
		a.log.Info("admission: the record holds an issue no held word is true of", "issue", row.Issue,
			"phase", issue.Phase, "status", issue.Status, "reason", record.HeldUnclassified)
	}
}

type phaseWorker struct {
	issue record.Issue
	root  record.Issue
	role  claim.Role
	token claim.Token
	run   record.Run
	step  record.RunningStep
}

func phaseWorkerRoot(issue record.Issue, byKey map[string]record.Issue, facts record.LineFacts) (record.Issue, bool) {
	if len(workflow.OpenStepsOf(issue)) == 0 || !record.AtWork(issue, facts.Gates[issue.Tree]) {
		return record.Issue{}, false
	}
	root, rooted := byKey[issue.Tree]
	if !rooted || root.Lingers() {
		return record.Issue{}, false
	}
	return root, true
}

func (a *Admission) phaseWorkersOf(project string, issue, root record.Issue, runs []record.Run) []phaseWorker {
	var workers []phaseWorker
	for _, step := range workflow.OpenStepsOf(issue) {
		run, found := record.RunOfStep(runs, issue.Key, step)
		if !found {
			continue
		}
		token, ours := run.ClaimOf(project)
		if !ours || slices.ContainsFunc(workers, func(worker phaseWorker) bool { return worker.token == token }) {
			continue
		}
		step.Role = run.Role
		if at, ok := run.Phase(); ok {
			step.Phase = at
		}
		workers = append(workers, phaseWorker{issue: issue, root: root, role: run.Role, token: token, run: run, step: step})
	}
	return workers
}

type stepReading struct {
	rows  map[string][]record.PhaseRow
	plans map[string]*record.StoredPlan
	runs  []record.Run
}

func (a *Admission) readSteps(ctx context.Context, tx pgx.Tx, issues []record.Issue) (stepReading, error) {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	rows, err := a.store.PhasesOf(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	plans, err := a.store.PlansOf(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	runs, err := a.store.OpenRuns(ctx, tx, keys)
	if err != nil {
		return stepReading{}, err
	}
	return stepReading{rows: rows, plans: plans, runs: runs}, nil
}

func stepRow(rows []record.PhaseRow, step record.RunningStep) record.PhaseRow {
	row, _ := record.StepRowOf(rows, step.Role, step.Task, step.Place.Position)
	return row
}

func (a *Admission) phaseWorkers(ctx context.Context, tx pgx.Tx, candidates []record.Issue,
	byKey map[string]record.Issue, facts record.LineFacts,
) ([]phaseWorker, map[claim.Token]record.RoleRun, error) {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return nil, nil, err
	}
	type selected struct{ issue, root record.Issue }
	var chosen []selected
	var issues []string
	for _, issue := range candidates {
		if root, ok := phaseWorkerRoot(issue, byKey, facts); ok {
			chosen = append(chosen, selected{issue: issue, root: root})
			issues = append(issues, issue.Key)
		}
	}
	open, err := a.store.OpenRuns(ctx, tx, issues)
	if err != nil {
		return nil, nil, err
	}
	var workers []phaseWorker
	var keys []record.RoleRunKey
	for _, c := range chosen {
		for _, worker := range a.phaseWorkersOf(project, c.issue, c.root, open) {
			workers = append(workers, worker)
			keys = append(keys, record.RunKey(worker.token, c.issue, worker.role))
		}
	}
	if len(keys) == 0 {
		return nil, nil, nil
	}
	runs, err := a.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return nil, nil, err
	}
	return workers, runs, nil
}

func (a *Admission) rootArchitectOf(project string, issue record.Issue) (phaseWorker, bool) {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() {
		return phaseWorker{}, false
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return phaseWorker{}, false
	}
	return phaseWorker{issue: issue, root: issue, role: claim.RoleArchitect, token: token}, true
}

func (a *Admission) silentWorkers(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts) ([]record.SilentIssue, error) {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	workers, runs, err := a.phaseWorkers(ctx, tx, issues, byKey, facts)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var silent []record.SilentIssue
	rowsOf := map[string][]record.PhaseRow{}
	for _, held := range workers {
		run := runs[held.token]
		gate := facts.Gates[held.issue.Tree]
		stepped := workflow.SilentPhaseWorker(held.issue, held.root, gate, held.role, held.step.Phase, run, a.workerSilence, now)
		background := !stepped && workflow.BackgroundStalledWorker(held.issue, held.root, gate, held.role, held.step.Phase, run, a.workerBackground, now)
		if !stepped && !background {
			continue
		}
		rows, read := rowsOf[held.issue.Key]
		if !read {
			if rows, err = a.store.Phases(ctx, tx, held.issue.Key); err != nil {
				return nil, err
			}
			rowsOf[held.issue.Key] = rows
		}
		owed, err := workflow.PhaseWorkerOwedTurn(ctx, a.store, a.engine.RepositoryRenames(), tx, held.issue, held.step.Phase, stepRow(rows, held.step))
		if err != nil {
			return nil, err
		}
		if !owed {
			continue
		}
		lastStep := run.Claim.Step.LastStep()
		entry := record.SilentIssue{Issue: held.issue.Key, Role: held.role, LastStep: lastStep,
			Silent: now.Sub(lastStep).Round(time.Minute).String()}
		if background {
			entry.BackgroundSince = run.Claim.ActivityBackgroundSince
		}
		silent = append(silent, entry)
	}
	slices.SortStableFunc(silent, func(x, y record.SilentIssue) int { return cmp.Compare(x.Issue, y.Issue) })
	return silent, nil
}

// Reconcile applies the Dispatch boot listing and retires the previous boot's rank decision
// before the first pass. It performs no Dispatch I/O itself.
//
// The read is a snapshot with no actor on it: in the snapshot alone, a session's own status write
// during a restart looks exactly like a human's move, though the caller can recover who made the
// status change a summary shows from its issue's event history (internal/daemon's listedWrite).
// Dispatch says how far each issue's event log has run, so a key the listing shows behind that
// log (record.Issue.Behind) — recorded or not, whatever its listed status — is held back rather
// than decided on now: the stream still holds those events (or the outbox that would still
// publish one), and a stale one can still redeliver after this read, unless the Dispatch
// consumer's position had already Reached target when the caller measured it. Then nothing more
// is coming for any of it, ever, so every summary applies now instead of holding a key nothing
// will later release. target and position are the caller's own single measurement of the stream
// and the Dispatch consumer, taken once for the whole call, not per issue.
//
// The listing reaches admission outside intake.ApplyFact, so each summary takes the store's own
// rule here as a fact takes it there (storetext.Strings), before anything compares it with a
// record: a title, a rank or a status the rule changes is stored as the rule makes it, and
// compared as listed it would be written again at every boot. That holds for a summary Reconcile
// defers too, which release applies later from memory.
//
// It answers the key of each summary it found older than an issue fact of its issue the daemon
// has already applied, so recorded nothing from (applySummary), in the order it met them. That
// fact decided the issue as it stood when it applied, and some of what it decided depends on what
// the daemon held then: a child's event applied while its parent had no record records nothing,
// and only a listing records such a child later. So a recovery keeps each such key in the scope of
// its next pass (internal/daemon's recoverRepositories), whose listing, read after that fact,
// decides it. Such a summary is found so before it could be held, so a summary Reconcile defers
// was no older than any fact applied when it was deferred, and release answers nothing: a fact
// applied after it was deferred, newer than it, that records nothing refreshes it
// (refreshHeldSummary) or leaves its own trace — a note, or its repository's recovery.
func (a *Admission) Reconcile(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target int64, position intake.DispatchConsumerPosition) ([]string, error) {
	return a.reconcile(ctx, tx, summaries, target, position, true)
}

// Recover reconciles a repository's listing without the boot's unconditional rank reset.
func (a *Admission) Recover(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target int64, position intake.DispatchConsumerPosition) ([]string, error) {
	return a.reconcile(ctx, tx, summaries, target, position, false)
}

func (a *Admission) reconcile(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target int64, position intake.DispatchConsumerPosition, boot bool) ([]string, error) {
	op := &operation{Admission: a}
	name := "admit.Recover"
	if boot {
		name = "admit.Reconcile"
	}
	op.fact = factRun{name: name, began: a.now()}
	ctx = context.WithValue(ctx, factReadsKey{}, new(int))
	var rankInputs []rankInput
	if boot {
		rankInputs = []rankInput{bootRankInput}
	} else {
		for _, s := range summaries {
			rankInputs = append(rankInputs, issueRankInput(s.Key, s.Seq, s.RankRevision, s.Status, s.Blockers))
		}
	}
	if err := op.observeRank(ctx, tx, rankInputs...); err != nil {
		return nil, err
	}
	summaries = storetext.Strings(summaries)
	issues, err := a.store.LiveIssues(ctx, tx, a.project)
	if err != nil {
		return nil, fmt.Errorf("list admission issues: %w", err)
	}
	facts, err := a.lineFacts(ctx, tx, issues)
	if err != nil {
		return nil, err
	}
	live := record.LiveRoots(issues, facts)

	caughtUp := position.Reached(target)
	deferred := make(map[string]intake.DispatchIssue)
	var refused []string
	for _, summary := range parentsFirst(summaries) {
		outcome, err := a.applySummary(ctx, tx, summary, live, !caughtUp)
		if err != nil {
			return nil, err
		}
		switch outcome {
		case summaryHeld:
			a.log.Debug("admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up",
				"issue", summary.Key, "status", summary.Status, "dispatch", summary.Seq)
			deferred[summary.Key] = summary
		case summaryStale:
			refused = append(refused, summary.Key)
		}
	}

	if len(deferred) > 0 {
		a.holdDeferred(deferred, target)
		a.log.Info("admission reconcile: holding roots for the Dispatch consumer to reach a stream position",
			"count", len(deferred), "target", target, "ack_floor", position.AckFloorStream)
	}

	_, released, err := op.promote(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := op.endPass(ctx, tx, released, false, true); err != nil {
		return nil, err
	}
	op.endFact(ctx)
	return refused, nil
}

func parentsFirst(summaries []intake.DispatchIssue) []intake.DispatchIssue {
	parents := make(map[string]string, len(summaries))
	for _, summary := range summaries {
		parents[summary.Key] = summary.Parent
	}
	depth := make(map[string]int, len(summaries))
	for _, summary := range summaries {
		for parent, steps := summary.Parent, 0; parent != "" && steps < len(summaries); steps++ {
			next, listed := parents[parent]
			if !listed {
				break
			}
			depth[summary.Key]++
			parent = next
		}
	}
	ordered := slices.Clone(summaries)
	slices.SortStableFunc(ordered, func(x, y intake.DispatchIssue) int { return cmp.Compare(depth[x.Key], depth[y.Key]) })
	return ordered
}

func (a *Admission) putNewRoot(ctx context.Context, tx pgx.Tx, observation intake.DispatchIssue, logOrphan bool) error {
	resolution, err := a.engine.ResolveIssueRepository(observation)
	if err != nil {
		return fmt.Errorf("resolve the repository of %s: %w", observation.Key, err)
	}
	if resolution.Refusal != "" {
		noted, err := a.engine.RefuseRecording(ctx, tx, observation.Key, observation.ResolvedRepo, resolution)
		if err != nil {
			return fmt.Errorf("say why %s is not admitted: %w", observation.Key, err)
		}
		if noted {
			pg.OnCommit(ctx, func() {
				a.log.Info("admission: not admitted; GitHub does not answer for its repository as one Legion's Apps reach", "issue", observation.Key,
					"resolved", observation.ResolvedRepo, "reason", resolution.Refusal)
			})
		}
		return nil
	}
	issue := record.Issue{
		Key:             observation.Key,
		Tree:            observation.Key,
		Project:         a.project,
		Title:           observation.Title,
		Parent:          record.ParentOf(observation.Parent),
		OwnState:        record.IssueAdmitted,
		Generation:      1,
		Status:          "todo",
		Rank:            observation.Rank,
		Priority:        observation.Priority,
		Resolved:        observation.Resolved,
		HandedOver:      observation.HandedOver,
		LastDispatchSeq: observation.Seq,
		DispatchStatus:  observation.Status,
		Repo:            resolution.Repo,
		DefaultBranch:   resolution.DefaultBranch,
		GitHubRepo:      resolution.GitHubRepo,
	}
	if issue.Ancestry, err = a.engine.Ancestry(ctx, tx, issue, observation.Ancestry); err != nil {
		return fmt.Errorf("read whether %s ran as a tree of its own: %w", observation.Key, err)
	}
	if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
		return fmt.Errorf("record admitted root %s: %w", observation.Key, err)
	}
	a.engine.HearRepository(ctx, issue.GitHubRepo)
	if err := a.drawExperiments(ctx, tx, issue.Key, config.ExperimentIssue, observation.CreatedAt); err != nil {
		return err
	}
	if logOrphan && observation.UnderParentOfItsProject() {
		pg.OnCommit(ctx, func() { a.log.Info("admission orphan", "issue", observation.Key, "parent", observation.Parent) })
	}
	return nil
}

func (a *Admission) drawExperiments(ctx context.Context, tx pgx.Tx, key string, unit config.ExperimentUnit, createdAt time.Time) error {
	return experiment.DrawAndRecord(ctx, tx, a.store, key, a.experiments, unit, a.engine.ExperimentSource(), a.now(), createdAt)
}

func (a *Admission) declaredAssignments() []record.DeclaredExperiment {
	settled := make([]record.DeclaredExperiment, 0, len(a.experiments))
	for _, declared := range a.experiments {
		if declared.Mode == config.ExperimentHash {
			continue
		}
		settled = append(settled, record.DeclaredExperiment{Experiment: declared.Name, Unit: string(declared.Unit)})
	}
	return settled
}

func (a *Admission) applySummary(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue, live map[string]struct{}, hold bool) (summaryOutcome, error) {
	stored, err := a.store.Issue(ctx, tx, summary.Key)
	if err != nil {
		return summaryApplied, fmt.Errorf("read reconciled issue %s: %w", summary.Key, err)
	}
	if stored == nil {
		stale, err := a.unrecordedSummaryStale(ctx, tx, summary)
		if err != nil {
			return summaryApplied, err
		}
		if stale {
			return summaryStale, nil
		}
	}
	outcome := summaryApplied
	if hold && (stored == nil && summary.Seq > 0 || stored != nil && stored.Behind(summary.Seq)) {
		if stored == nil || !summary.LinksKnown || !summaryLevel(*stored, summary) {
			return summaryHeld, nil
		}
		outcome = summaryHeld
	}
	if err := a.applyListed(ctx, tx, summary, stored, live); err != nil {
		return summaryApplied, err
	}
	if summary.LinksKnown {
		if err := a.engine.TakeRead(ctx, tx, summary); err != nil {
			return summaryApplied, fmt.Errorf("take the links of the read of %s: %w", summary.Key, err)
		}
	}
	return outcome, nil
}

func summaryLevel(stored record.Issue, summary intake.DispatchIssue) bool {
	return summary.Status == stored.DispatchStatus && stored.Status == stored.DispatchStatus &&
		summary.HandedOver == stored.HandedOver && storetext.Text(summary.Parent) == intake.ParentKey(stored.Parent)
}

type summaryOutcome uint8

const (
	summaryApplied summaryOutcome = iota
	summaryStale
	summaryHeld
)

func (a *Admission) applyListed(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue, stored *record.Issue, live map[string]struct{}) error {
	handed := summary.HandedOver
	if stored == nil {
		if summary.LabelledTriageRoot() && summary.LabelSetByPerson() {
			return a.queuePersonHandover(ctx, tx, summary.Key, "triage", "listing")
		}
		if summary.Status != "todo" {
			return nil
		}
		if summary.Parent != "" {
			if _, err := a.engine.Apply(ctx, tx, summary); err != nil {
				return fmt.Errorf("record %s under its parent's tree: %w", summary.Key, err)
			}
			recorded, err := a.store.Issue(ctx, tx, summary.Key)
			if err != nil {
				return fmt.Errorf("re-read %s after recording it under its parent's tree: %w", summary.Key, err)
			}
			if recorded != nil {
				return nil
			}
		}
		if !handed {
			a.log.Debug("admission: not handed to Legion", "issue", summary.Key, "label", dispatch.LegionLabel)
			return nil
		}
		return a.putNewRoot(ctx, tx, summary, false)
	}
	if stored.Outdates(record.ReadSeq, summary.Seq) {
		return nil
	}
	if err := a.engine.ApplyRepositoryChange(ctx, tx, *stored, summary); err != nil {
		return err
	}
	seq := max(stored.LastDispatchSeq, summary.Seq)
	status := stored.Status
	moves := summary.Status != stored.Status
	if !moves && summary.Status == record.DoneStatus && stored.Phase == phase.Done && stored.DispatchStatus != record.DoneStatus &&
		stored.Behind(summary.Seq) {
		decides, err := a.engine.PersonsMoveDecides(ctx, tx, *stored)
		if err != nil {
			return fmt.Errorf("read whether a person's done of %s ends what it may end: %w", summary.Key, err)
		}
		moves = decides
	}
	if moves && stored.Behind(summary.Seq) {
		if _, err := a.engine.Apply(ctx, tx, summary); err != nil {
			return fmt.Errorf("apply engine transition for %s: %w", summary.Key, err)
		}
		refreshed, err := a.store.Issue(ctx, tx, summary.Key)
		if err != nil {
			return fmt.Errorf("re-read %s after its engine transition: %w", summary.Key, err)
		}
		if !refreshed.Behind(summary.Seq) {
			return nil
		}
		stored, status = refreshed, summary.Status
	}
	o := observed{
		Title: summary.Title, Parent: summary.Parent, Rank: summary.Rank, Priority: summary.Priority, Resolved: summary.Resolved,
		Status: status, Shown: summary.Status, Ancestry: summary.Ancestry, HandedOver: handed, Seq: seq,
	}
	if summary.Status == "todo" && handed && stored.Readmittable() && !stored.Outdates(record.EventSeq, summary.Seq) {
		return a.readmitRequest(ctx, tx, *stored, o, workflow.RequestOf(summary))
	}
	if summary.Status == "todo" && stored.Status == "in_progress" {
		if _, running := live[stored.Tree]; running {
			if stored.Behind(summary.Seq) {
				o.Status = stored.Status
				return a.recordObservation(ctx, tx, *stored, o)
			}
			if stored.Priority == o.Priority && stored.Resolved == o.Resolved {
				return nil
			}
			stored.Priority, stored.Resolved = o.Priority, o.Resolved
			if err := a.engine.WriteIssue(ctx, tx, *stored); err != nil {
				return fmt.Errorf("record the priorities the listing shows of %s: %w", stored.Key, err)
			}
			return nil
		}
	}
	if err := a.strandedRequest(ctx, tx, *stored, summary.Status, workflow.RequestOf(summary)); err != nil {
		return err
	}
	return a.recordObservation(ctx, tx, *stored, o)
}

func (a *Admission) unrecordedSummaryStale(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue) (bool, error) {
	applied, err := a.store.DispatchIssueApplied(ctx, tx, summary.Key)
	if err != nil {
		return false, fmt.Errorf("read how far the daemon has applied the issue facts of %s: %w", summary.Key, err)
	}
	if !record.Outdated(record.ReadSeq, applied, summary.Seq) {
		return false, nil
	}
	a.log.Debug("admission: the listing is older than an issue fact of the issue the daemon applied; it records nothing",
		"issue", summary.Key, "listed", summary.Seq, "applied", applied)
	return true, nil
}

func (a *Admission) applyObservation(ctx context.Context, tx pgx.Tx, stored record.Issue, observation intake.DispatchIssue) error {
	if stored.Outdates(record.EventSeq, observation.Seq) {
		return nil
	}
	handed := observation.HandedOver
	o := observed{
		Title: observation.Title, Parent: observation.Parent, Rank: observation.Rank, Priority: observation.Priority, Resolved: observation.Resolved,
		Status: observation.Status, Shown: observation.Status, Ancestry: observation.Ancestry, HandedOver: handed, Seq: observation.Seq,
	}
	if observation.DaemonActor && observation.HandedOver && observation.Status == "todo" {
		if handover, err := a.store.Handover(ctx, tx, stored.Key); err != nil || handover == nil {
			if err != nil {
				return err
			}
		} else if stored.Tree == handover.Tree {
			root, err := a.store.Issue(ctx, tx, handover.Tree)
			if err != nil {
				return err
			}
			if !handover.Cancelled && root != nil && root.LingersAt(handover.Generation) {
				pg.OnCommit(ctx, func() {
					a.log.Info("admission hand-over", "issue", stored.Key, "tree", handover.Tree, "linger", handover.Generation)
				})
				return a.readmitHanded(ctx, tx, stored, o, requestOn(stored, observation))
			}
		}
	}
	if observation.Status == "todo" && handed && stored.Readmittable() {
		return a.readmitRequest(ctx, tx, stored, o, workflow.RequestOf(observation))
	}
	orphan, err := a.orphan(ctx, tx, stored, observation.Status, handed)
	if err != nil {
		return err
	}
	if orphan {
		pg.OnCommit(ctx, func() { a.log.Info("admission orphan", "issue", stored.Key, "parent", observation.Parent) })
		return a.readmitOrphan(ctx, tx, stored, o, requestOn(stored, observation))
	}
	if err := a.strandedRequest(ctx, tx, stored, observation.Status, workflow.RequestOf(observation)); err != nil {
		return err
	}
	return a.recordObservation(ctx, tx, stored, o)
}

func (a *Admission) consumeHandover(ctx context.Context, tx pgx.Tx, fact intake.Handover) error {
	stored, err := a.store.Issue(ctx, tx, fact.Issue)
	if err != nil || stored == nil {
		return err
	}
	handover, err := a.store.Handover(ctx, tx, fact.Issue)
	if err != nil || handover == nil || handover.Cancelled || handover.Tree != fact.Tree || handover.Generation != fact.Generation || stored.Tree != fact.Tree {
		return err
	}
	root, err := a.store.Issue(ctx, tx, fact.Tree)
	if err != nil || root == nil || !root.LingersAt(fact.Generation) {
		return err
	}
	if fact.ResolvedRepo != "" && !stored.Outdates(record.ReadSeq, fact.Seq) {
		change := intake.DispatchIssue{
			Key:                   fact.Issue,
			ResolvedRepo:          fact.ResolvedRepo,
			RepositoryRead:        fact.RepositoryRead,
			RepositoryRefusal:     fact.RepositoryRefusal,
			RepositoryRefusalKind: fact.RepositoryRefusalKind,
			PreparedAgainst:       fact.PreparedAgainst,
		}
		if err := a.engine.ApplyRepositoryChange(ctx, tx, *stored, change); err != nil {
			return err
		}
	}
	pg.OnCommit(ctx, func() {
		a.log.Info("admission hand-over", "issue", fact.Issue, "tree", fact.Tree, "linger", fact.Generation, "via", "outbox")
	})
	o := observed{
		Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved, Ancestry: stored.Ancestry, Seq: stored.LastDispatchSeq,
	}
	return a.readmitHanded(ctx, tx, *stored, o, workflow.RecordedRequest(*stored))
}

func (a *Admission) orphan(ctx context.Context, tx pgx.Tx, stored record.Issue, status string, handed bool) (bool, error) {
	if status != "todo" || !handed || claim.IsTreeRoot(stored.Key, stored.Tree) || (stored.Status == "todo" && stored.HandedOver) {
		return false, nil
	}
	root, err := a.store.Issue(ctx, tx, stored.Tree)
	if err != nil {
		return false, fmt.Errorf("read the tree root of %s: %w", stored.Key, err)
	}
	if root == nil {
		return true, nil
	}
	live, err := record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps())
	if err != nil {
		return false, fmt.Errorf("read whether %s's tree is live: %w", stored.Key, err)
	}
	return !live, nil
}

type observed struct {
	Title, Parent, Rank, Status, Shown string
	Priority                           record.Priority
	Resolved                           record.Resolved
	Ancestry                           []string
	HandedOver                         bool
	Seq                                int64
}

func (a *Admission) recordObservation(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed) error {
	ancestry, err := a.engine.Ancestry(ctx, tx, stored, o.Ancestry)
	if err != nil {
		return fmt.Errorf("read whether %s ran as a tree of its own: %w", stored.Key, err)
	}
	if stored.Title == o.Title && stored.Rank == o.Rank && stored.Priority == o.Priority && stored.Resolved == o.Resolved && stored.Status == o.Status && stored.DispatchStatus == o.Shown &&
		stored.HandedOver == o.HandedOver && sameParent(stored.Parent, record.ParentOf(o.Parent)) && stored.LastDispatchSeq == o.Seq &&
		slices.Equal(stored.Ancestry, ancestry) {
		return nil
	}
	stored.Title = o.Title
	stored.Parent = record.ParentOf(o.Parent)
	stored.Rank = o.Rank
	stored.Priority = o.Priority
	stored.Resolved = o.Resolved
	stored.Status = o.Status
	stored.DispatchStatus = o.Shown
	stored.HandedOver = o.HandedOver
	stored.LastDispatchSeq = o.Seq
	stored.Ancestry = ancestry
	if err := a.engine.WriteIssue(ctx, tx, stored); err != nil {
		return fmt.Errorf("record observation of %s: %w", stored.Key, err)
	}
	return nil
}

func (a *Admission) readmit(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed, carry bool) error {
	if stored.Generation == ^uint64(0) {
		return fmt.Errorf("re-admit %s: generation overflows", stored.Key)
	}
	orphan := carry && !claim.IsTreeRoot(stored.Key, stored.Tree)
	oldTree, oldGeneration := stored.Tree, stored.Generation
	oldBinding := stored.LiveSlotBinding()
	var gates map[record.DesignStep]record.DesignGate
	var pulls []record.PullRequest
	var err error
	if orphan {
		if err := a.engine.PrepareCarriedReviewHistory(ctx, tx, stored); err != nil {
			return fmt.Errorf("preserve review history of re-admitted orphan %s: %w", stored.Key, err)
		}
	}
	if oldTree != stored.Key {
		if gates, err = a.leaveTree(ctx, tx, &stored, orphan); err != nil {
			return err
		}
	}
	if orphan {
		pulls, err = a.store.TaskPullRequests(ctx, tx, stored.Key)
		if err != nil {
			return fmt.Errorf("read the pull requests of re-admitted orphan %s: %w", stored.Key, err)
		}
	}
	stored.Project = a.project
	stored.Title = o.Title
	stored.HandedOver = true
	stored.Parent = record.ParentOf(o.Parent)
	stored.Tree = stored.Key
	stored.Ancestry = nil
	carriedWait := stored.ChildrenWait
	stored.SetChildrenWait(nil)
	if !orphan {
		if err := a.engine.ReleaseHeldTasks(ctx, tx, stored); err != nil {
			return fmt.Errorf("release the held tasks of re-admitted %s: %w", stored.Key, err)
		}
		stored.OwnState, stored.Awaiting = record.IssueAdmitted, nil
		if !claim.IsTreeRoot(stored.Key, oldTree) {
			stored.TakenBack = false
		}
		if stored.Ancestry, err = a.engine.Ancestry(ctx, tx, stored, o.Ancestry); err != nil {
			return fmt.Errorf("read whether re-admitted %s ran as a tree of its own: %w", stored.Key, err)
		}
	}
	stored.Generation++
	stored.TreeGeneration = stored.Generation
	stored.ReadmittedGeneration, stored.ReadmittedSeq = stored.Generation, o.Seq
	stored.NextChange, stored.MergerCompletionOwed = 0, false
	stored.Status, stored.DispatchStatus = "todo", "todo"
	stored.Rank = o.Rank
	stored.Priority = o.Priority
	stored.Resolved = o.Resolved
	stored.LingerUntil = nil
	stored.LastDispatchSeq = o.Seq
	written := stored
	if orphan {
		if err := a.store.CarryPlan(ctx, tx, stored.Key, oldGeneration, stored.Generation, true); err != nil {
			return fmt.Errorf("carry the plan to re-admitted orphan %s: %w", stored.Key, err)
		}
		if err := a.engine.EnterCarriedVerification(ctx, tx, &written); err != nil {
			return fmt.Errorf("enter carried verification of re-admitted orphan %s: %w", stored.Key, err)
		}
		written.Phase, written.Hold = phase.Admitted, nil
	}
	if err := a.engine.WriteIssue(ctx, tx, written); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if err := a.engine.EndOpenRetro(ctx, tx, stored, record.RetroEndTodo); err != nil {
		return fmt.Errorf("end the open retro of re-admitted %s: %w", stored.Key, err)
	}
	if !orphan {
		if err := a.engine.CarryOpenRequests(ctx, tx, stored.Key, stored.Generation); err != nil {
			return fmt.Errorf("carry the open requests of re-admitted %s: %w", stored.Key, err)
		}
	}
	if err := a.store.MarkIssueMoved(ctx, tx, stored.Key, a.now()); err != nil {
		return err
	}
	if err := a.engine.RetireOpenLook(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if err := a.store.OweMembers(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if err := a.store.StartHandout(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if err := a.store.RestartCaughtUp(ctx, tx, stored.Key); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if oldTree != stored.Key {
		if err := a.carryLeftTree(ctx, tx, stored.Key, oldTree); err != nil {
			return err
		}
	}
	if orphan {
		for _, pr := range pulls {
			pr.Run = nil
			if err := a.store.PutPullRequest(ctx, tx, pr); err != nil {
				return fmt.Errorf("carry pull request #%d on %s to re-admitted orphan %s: %w", pr.Number, pr.Branch, stored.Key, err)
			}
		}
		if err := a.store.CarryProductionChecks(ctx, tx, stored.Key, stored.Tree, oldGeneration, stored.Generation); err != nil {
			return fmt.Errorf("carry the production checks to re-admitted orphan %s: %w", stored.Key, err)
		}
		if oldBinding != nil {
			moved := *oldBinding
			moved.Tree, moved.Generation = stored.Tree, stored.Generation
			if err := a.store.BindSlot(ctx, tx, stored.Key, moved); err != nil {
				return err
			}
			stored.SlotBinding = &moved
		}
		if err := a.store.CarryRunRetro(ctx, tx, stored.Key, oldGeneration, stored.Generation, stored.Tree); err != nil {
			return fmt.Errorf("carry the run record to re-admitted orphan %s: %w", stored.Key, err)
		}
		if err := a.engine.WritePlan(ctx, tx, stored); err != nil {
			return fmt.Errorf("write the plan of re-admitted orphan %s: %w", stored.Key, err)
		}
		if err := a.carryGateTo(ctx, tx, stored, gates); err != nil {
			return err
		}
		if carriedWait != nil {
			carried, err := a.store.Issue(ctx, tx, stored.Key)
			if err != nil {
				return err
			}
			if carried == nil {
				return fmt.Errorf("hold the carried start of %s: its new generation is not recorded", stored.Key)
			}
			scope, role, err := a.engine.TaskStepScope(ctx, tx, *carried, carriedWait.Owner.String())
			if err != nil {
				return err
			}
			_, err = a.engine.HoldPromotedStart(ctx, tx, scope, role, carriedWait.Task, carriedWait.TaskPull, false, carried.Readmitted())
			if err != nil {
				return fmt.Errorf("hold the carried start of %s at generation %d on its open children: %w", stored.Key, stored.Generation, err)
			}
		}
		resumed, err := a.store.Issue(ctx, tx, stored.Key)
		if err != nil {
			return err
		}
		if resumed == nil {
			return fmt.Errorf("start the carried waits for agents of %s: its new generation is not recorded", stored.Key)
		}
		if err := a.engine.StartCarriedAgentWaits(ctx, tx, *resumed, oldGeneration); err != nil {
			return fmt.Errorf("start the carried waits for agents of re-admitted orphan %s at generation %d: %w", stored.Key, stored.Generation, err)
		}
		return nil
	}
	if claim.IsTreeRoot(stored.Key, oldTree) {
		if err := a.endTreeGeneration(ctx, tx, oldTree, oldGeneration); err != nil {
			return err
		}
	}
	if err := a.keepStaleApproval(ctx, tx, stored.Key); err != nil {
		return err
	}
	return a.engine.ClearTreeGeneration(ctx, tx, stored.Tree, oldGeneration, a.now())
}

func (a *Admission) carriedGate(ctx context.Context, tx pgx.Tx, key string, gate record.DesignGate) (*record.DesignGate, error) {
	gate.Issue, gate.Carried = key, true
	standing := ""
	if gate.OnBasis() {
		standing = gate.Basis.Issue
		accepted, _, err := record.BasisAcceptance(ctx, a.store, tx, standing)
		if err != nil {
			return nil, err
		}
		if accepted != "" {
			a.log.Info("admission carry: no row for a step whose basis is on an accepted ancestor", "issue", key,
				"step", gate.Step.OrSpec(), "ancestor", standing, "accepted", accepted)
			return nil, nil
		}
	}
	gate = record.EndPendingBasis(gate)
	var rests []string
	for _, ancestor := range gate.RestsOn {
		if ancestor != standing {
			accepted, _, err := record.BasisAcceptance(ctx, a.store, tx, ancestor)
			if err != nil {
				return nil, err
			}
			if accepted != "" {
				a.log.Info("admission carry: no rest on an accepted ancestor", "issue", key, "step", gate.Step.OrSpec(),
					"ancestor", ancestor, "accepted", accepted)
				continue
			}
		}
		rests = append(rests, ancestor)
	}
	gate.RestsOn = rests
	return &gate, nil
}

func (a *Admission) releaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) error {
	released, err := a.store.ReleaseTreeSlots(ctx, tx, tree)
	if err != nil || len(released) == 0 {
		return err
	}
	own, err := a.store.SlottedIssues(ctx, tx, a.project)
	if err != nil {
		return err
	}
	var moves passMoves
	for i, key := range released {
		inUse := len(own) + len(released) - 1 - i
		a.logSlot(ctx, "released", key, inUse)
		moves.take(key, record.TakenRootReadmitted, inUse)
	}
	a.logPassMoves(ctx, &moves)
	return nil
}

func (a *Admission) keepStaleApproval(ctx context.Context, tx pgx.Tx, key string) error {
	steps := a.engine.GatedSteps()
	if len(steps) == 0 {
		return a.store.DropReadmittedApproval(ctx, tx, key)
	}
	gates, err := a.store.GatesOf(ctx, tx, key)
	if err != nil {
		return fmt.Errorf("read the gate of re-admitted %s: %w", key, err)
	}
	unregistered := false
	for _, step := range record.TreeSteps(steps, gates) {
		gate, ok := gates[step]
		if !ok {
			unregistered = true
			continue
		}
		if approved := gate.ApprovedByPerson(); approved != nil && approved.Version < gate.LatestVersion &&
			!record.GateOpen(record.CloseBasis(gate)) {
			return a.store.KeepReadmittedApproval(ctx, tx, key, record.KeptApproval{
				Step: step, Artifact: gate.ArtifactID, Approved: approved.Version, Latest: gate.LatestVersion})
		}
	}
	if unregistered {
		return nil
	}
	return a.store.DropReadmittedApproval(ctx, tx, key)
}

func (a *Admission) releaseSlots(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts, moves *passMoves) ([]string, error) {
	own, err := a.store.SlottedIssues(ctx, tx, a.project)
	if err != nil {
		return nil, fmt.Errorf("list this project's slotted issues: %w", err)
	}
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	live := record.LiveRoots(issues, facts)
	inUse := len(own)
	var released []string
	for _, issue := range own {
		_, running := live[issue.Tree]
		root := byKey[issue.Tree]
		if facts.NeedsSlot(issue, root, running) {
			continue
		}
		if err := a.store.ReleaseSlot(ctx, tx, issue.Key); err != nil {
			return nil, fmt.Errorf("release the slot of %s: %w", issue.Key, err)
		}
		inUse--
		released = append(released, issue.Key)
		a.logSlot(ctx, "released", issue.Key, inUse)
		moves.take(issue.Key, releaseReason(issue, root, running), inUse)
	}
	for _, issue := range issues {
		if issue.ReleasedForWaitAt == nil {
			continue
		}
		_, running := live[issue.Tree]
		if facts.NeedsSlot(issue, byKey[issue.Tree], running) {
			continue
		}
		if err := a.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
			return nil, fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
		}
	}
	return released, nil
}

func (a *Admission) releaseSlotsForWaits(ctx context.Context, tx pgx.Tx, issues []record.Issue,
	slots []record.Slot, facts record.LineFacts, moves *passMoves,
) ([]string, error) {
	own := record.OwnSlots(issues, slots)
	inUse := len(own)
	var released []string
	for _, slot := range own {
		waits, waiting := facts.Waits[slot.Issue]
		if !waiting {
			continue
		}
		if err := a.store.ReleaseSlotForWait(ctx, tx, slot.Issue, a.now()); err != nil {
			return released, fmt.Errorf("release the slot of %s for what it waits on: %w", slot.Issue, err)
		}
		inUse--
		released = append(released, slot.Issue)
		a.logSlot(ctx, "released", slot.Issue, inUse)
		moves.take(slot.Issue, waitReason(slot.Issue, waits, facts), inUse)
	}
	return released, nil
}

func (a *Admission) childrenWaits(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot, facts record.LineFacts,
	held func(string) bool,
) (bool, error) {
	pass := a.forgetRetroHeldReads(facts.RetroHolds)
	var parents []record.Issue
	for _, issue := range issues {
		if _, open := facts.StartedParentWaits[issue.Key]; open || issue.WaitsOnChildren() || record.HeldForChildren(issue) {
			parents = append(parents, issue)
		}
	}
	if len(parents) == 0 {
		return false, nil
	}
	slices.SortFunc(parents, func(left, right record.Issue) int { return cmp.Compare(left.Key, right.Key) })
	running := record.RunningRoots(issues, facts)
	owed := owedStartsByIssue(facts.OwedRows)
	slotted := slottedIssues(slots)
	returning := make(map[string]bool)
	for _, root := range issues {
		if startsMembersThisPass(root, facts, held, slotted) {
			returning[root.Key] = true
		}
	}
	wrote := false
	for _, parent := range parents {
		if parent.Project != a.project || !record.InWorkflow(parent) || held(parent.Key) {
			continue
		}
		if _, runs := running[parent.Tree]; !runs {
			continue
		}
		wait, open := facts.StartedParentWaits[parent.Key]
		switch {
		case record.HeldForChildren(parent):
			read := retroHeldRead{moved: parent.MovedAt, holds: facts.RetroHolds[parent.Key]}
			if !a.readsHeldRetro(parent.Key, read) {
				continue
			}
			released, err := a.engine.StartHeldRetro(ctx, tx, parent)
			if err != nil {
				return wrote, fmt.Errorf("start the held retro of %s: %w", parent.Key, err)
			}
			if !released {
				a.rememberHeldRetro(ctx, pass, parent.Key, read)
			}
			wrote = wrote || released
		case parent.WaitsOnChildren() && !open:
			if err := a.engine.ReturnFromChildren(ctx, tx, parent); err != nil {
				return wrote, fmt.Errorf("take %s back from awaiting_children to the step its return takes: %w", parent.Key, err)
			}
			wrote = true
		case open && parent.WaitsOnChildren():
			kept, err := a.engine.KeepWaitChildren(ctx, tx, parent, wait.Open)
			if err != nil {
				return wrote, fmt.Errorf("keep the open children of %s's wait: %w", parent.Key, err)
			}
			wrote = wrote || kept
		case open && !returning[parent.Tree]:
			moved, err := a.engine.StopForChildren(ctx, tx, parent, wait.Open, owed[parent.Key])
			if err != nil {
				return wrote, fmt.Errorf("move %s to awaiting_children: %w", parent.Key, err)
			}
			wrote = wrote || moved
		}
	}
	return wrote, nil
}

func owedStartsByIssue(rows []record.OwedStart) map[string][]record.OwedStart {
	owed := make(map[string][]record.OwedStart)
	for _, start := range rows {
		owed[start.Issue] = append(owed[start.Issue], start)
	}
	return owed
}

type retroHeldRead struct {
	moved time.Time
	holds record.RetroHolds
}

func (r retroHeldRead) same(other retroHeldRead) bool {
	return r.moved.Equal(other.moved) && slices.Equal(r.holds.Beneath, other.holds.Beneath) &&
		slices.Equal(r.holds.Resting, other.holds.Resting) && slices.Equal(r.holds.Open, other.holds.Open)
}

func (a *Admission) readsHeldRetro(key string, read retroHeldRead) bool {
	if read.holds.None() {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	last, seen := a.retroHeldReads[key]
	return !seen || !last.same(read)
}

func (a *Admission) forgetRetroHeldReads(held map[string]record.RetroHolds) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	maps.DeleteFunc(a.retroHeldReads, func(key string, _ retroHeldRead) bool {
		_, still := held[key]
		return !still
	})
	a.retroHeldPass++
	return a.retroHeldPass
}

func (a *Admission) rememberHeldRetro(ctx context.Context, pass uint64, key string, read retroHeldRead) {
	pg.OnCommit(ctx, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.retroHeldPass == pass {
			a.retroHeldReads[key] = read
		}
	})
}

type passWaits struct {
	pass      uint64
	on        map[string][]string
	order     []string
	unreached map[string]struct{}
}

func (a *Admission) readWaits() *passWaits {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.waitsPass++
	return &passWaits{pass: a.waitsPass, on: make(map[string][]string)}
}

func (w *passWaits) reach(key string, on []string) {
	if _, reached := w.on[key]; !reached {
		w.order = append(w.order, key)
	}
	w.on[key] = on
}

func (w *passWaits) stop(rest []record.LineEntry) {
	for _, candidate := range rest {
		if _, reached := w.on[candidate.Issue.Key]; !reached {
			if w.unreached == nil {
				w.unreached = make(map[string]struct{})
			}
			w.unreached[candidate.Issue.Key] = struct{}{}
		}
	}
}

func (a *Admission) logWaits(ctx context.Context, waits *passWaits) {
	pg.OnCommit(ctx, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.waitsPass != waits.pass {
			return
		}
		for _, key := range slices.Sorted(maps.Keys(a.waitsLogged)) {
			if _, unreached := waits.unreached[key]; unreached || len(waits.on[key]) > 0 {
				continue
			}
			a.log.Info("admission no longer waits for what this issue waited on", "issue", key, "blockers", a.waitsLogged[key])
			delete(a.waitsLogged, key)
		}
		for _, key := range waits.order {
			on := waits.on[key]
			if logged, seen := a.waitsLogged[key]; len(on) == 0 || seen && sameIssues(logged, on) {
				continue
			}
			a.log.Info("admission waits for what this issue waits on", "issue", key, "blockers", on)
			a.waitsLogged[key] = slices.Clone(on)
		}
	})
}

func sameIssues(left, right []string) bool {
	within := func(keys, set []string) bool {
		return !slices.ContainsFunc(keys, func(key string) bool { return !slices.Contains(set, key) })
	}
	return within(left, right) && within(right, left)
}

func (a *Admission) logSlot(ctx context.Context, change, issue string, inUse int) {
	pg.OnCommit(ctx, func() { a.log.Info("admission: slot "+change, "issue", issue, "slots", inUse, "cap", a.cap) })
}

func (a *Admission) grantSlot(ctx context.Context, tx pgx.Tx, issue record.Issue, slots []record.Slot, now time.Time) (record.Slot, error) {
	slot := record.Slot{Issue: issue.Key, Index: nextSlotIndex(slots), AdmittedAt: now}
	if err := a.store.PutSlot(ctx, tx, slot); err != nil {
		return record.Slot{}, fmt.Errorf("put admission slot for %s: %w", issue.Key, err)
	}
	if issue.ReleasedForWaitAt != nil {
		if err := a.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
			return record.Slot{}, fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
		}
	}
	return slot, nil
}

func (a *Admission) restoreOwedSlots(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot, facts record.LineFacts, moves *passMoves) (bool, error) {
	var live map[string]struct{}
	var byKey map[string]record.Issue
	var held map[string]bool
	var inUse int
	restored := false
	var now time.Time
	for _, issue := range issues {
		if b := issue.LiveSlotBinding(); b == nil || !b.Owed {
			continue
		}
		if live == nil {
			now = a.now()
			live = record.LiveRoots(issues, facts)
			byKey = make(map[string]record.Issue, len(issues))
			for _, member := range issues {
				byKey[member.Key] = member
			}
			held = make(map[string]bool, len(slots))
			for _, slot := range record.OwnSlots(issues, slots) {
				held[slot.Issue] = true
				inUse++
			}
		}
		_, running := live[issue.Tree]
		if !held[issue.Key] && facts.NeedsSlot(issue, byKey[issue.Tree], running) {
			slot, err := a.grantSlot(ctx, tx, issue, slots, now)
			if err != nil {
				return false, err
			}
			slots = append(slots, slot)
			inUse++
			restored = true
			a.logSlot(ctx, "taken", issue.Key, inUse)
			moves.giveBy(issue.Key, record.GivenApprovalRestore, inUse)
		}
		if err := a.store.ClearSlotOwed(ctx, tx, issue.Key); err != nil {
			return false, err
		}
	}
	workflow.SlotOwedAccounted(ctx)
	return restored, nil
}

func (a *Admission) logOnCommit(ctx context.Context, msg string, args ...any) {
	pg.OnCommit(ctx, func() { a.log.Info(msg, args...) })
}

func (a *operation) promote(ctx context.Context, tx pgx.Tx) (int, []string, error) {
	return a.promoteHolds(ctx, tx, true, signals.PassEvent)
}

func (a *operation) promoteHolds(ctx context.Context, tx pgx.Tx, respectHolds bool, kind signals.PassKind) (admitted int, released []string, err error) {
	run := a.beginPass()
	defer func() {
		if run != nil {
			run.admitted += admitted
			run.released += len(released)
		}
	}()
	var moves passMoves
	defer a.logPassMoves(ctx, &moves)
	floor, paused, err := a.readStallFloor(ctx, tx)
	if err != nil || paused {
		if run != nil {
			run.paused = paused
		}
		return 0, nil, err
	}
	a.passCatchUpReleases(ctx)
	gate, err := a.gateFor(ctx, tx, kind)
	if err != nil {
		return 0, nil, err
	}
	a.reportFlowWake(ctx, gate.flow)
	defer func() {
		if err == nil {
			err = record.ClearFlowHoldsOutside(ctx, tx, a.project, slices.Collect(maps.Keys(gate.flow.held)))
		}
	}()
	read, err := a.adoptQueuedRoots(ctx, tx, respectHolds)
	if err != nil {
		return 0, nil, err
	}
	issues, slots, facts := read.issues, read.slots, read.facts
	heldKeys := a.catchingUpFor
	if respectHolds {
		heldKeys = func(key string) bool { return a.held(key) || a.catchingUpFor(key) }
	}
	_, changed, err := a.engine.ReconcileAwaiting(ctx, tx, a.project, issues, heldKeys)
	if err != nil {
		return 0, nil, fmt.Errorf("reconcile the roots waiting on a person: %w", err)
	}
	if changed {
		if read, err = a.readPass(ctx, tx); err != nil {
			return 0, nil, err
		}
		issues, slots, facts = read.issues, read.slots, read.facts
	}
	waited, err := a.childrenWaits(ctx, tx, issues, slots, facts, heldKeys)
	if err != nil {
		return 0, nil, err
	}
	if waited {
		if read, err = a.readPass(ctx, tx); err != nil {
			return 0, nil, err
		}
		issues, slots, facts = read.issues, read.slots, read.facts
	}
	released, err = a.releaseSlots(ctx, tx, issues, facts, &moves)
	if err != nil {
		return 0, nil, err
	}
	if len(released) > 0 {
		if slots, err = a.store.Slots(ctx, tx); err != nil {
			return 0, released, fmt.Errorf("list admission slots: %w", err)
		}
	}
	fenced, err := a.finishFencedStarts(ctx, tx, issues, facts)
	if err != nil {
		return 0, released, err
	}
	if fenced {
		if read, err = a.readPass(ctx, tx); err != nil {
			return 0, released, err
		}
		issues, slots, facts = read.issues, read.slots, read.facts
	}
	now := a.now()
	rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project, issues, record.OwnSlots(issues, slots), facts, nil, now)
	if err != nil {
		return 0, released, err
	}
	refreshLine := func() error {
		var err error
		if read, err = a.readPass(ctx, tx); err != nil {
			return err
		}
		issues, slots = read.issues, read.slots
		rows, facts, line, dropped, err = blockers.JudgeLine(ctx, tx, a.store, a.project, issues, record.OwnSlots(issues, slots), read.facts, rows, a.now())
		return err
	}
	acceptancesChanged, err := blockers.AcceptStartedMerges(ctx, tx, a.store, rows, issues, slots, facts, now)
	if err != nil {
		return 0, released, err
	}
	if acceptancesChanged {
		if err := refreshLine(); err != nil {
			return 0, released, err
		}
	}
	read.slots = slots
	judgement := a.judged(read, rows, facts, line, dropped)
	waiting, err := a.releaseSlotsForWaits(ctx, tx, issues, slots, facts, &moves)
	if err != nil {
		return 0, append(released, waiting...), err
	}
	released = append(released, waiting...)
	unslotted, err := a.releaseUnslotted(ctx, tx, issues, record.LiveRoots(issues, facts), facts.ChildWaits, respectHolds)
	if err != nil {
		return 0, released, err
	}
	if len(waiting) > 0 || unslotted {
		if err := refreshLine(); err != nil {
			return 0, released, err
		}
		judgement = a.judged(read, rows, facts, line, dropped)
	}
	wrote, err := a.returnMembersOfRunningTrees(ctx, tx, issues, slots, facts, heldKeys, gate.flow)
	if err != nil {
		return 0, released, err
	}
	if wrote {
		if err := refreshLine(); err != nil {
			return 0, released, err
		}
		judgement = a.judged(read, rows, facts, line, dropped)
	}
	restored, err := a.restoreOwedSlots(ctx, tx, issues, slots, facts, &moves)
	if err != nil {
		return 0, released, err
	}
	if restored {
		if err := refreshLine(); err != nil {
			return 0, released, err
		}
		judgement = a.judged(read, rows, facts, line, dropped)
	}
	if err := a.markSlotWaits(ctx, tx, issues, slots, rows, facts); err != nil {
		return 0, released, err
	}
	if err := a.tellChildrenFirst(ctx, tx, issues, facts); err != nil {
		return 0, released, err
	}
	if err := a.tellStalledTrees(ctx, tx, issues, facts, slots, line, dropped, rows, floor, gate); err != nil {
		return 0, released, err
	}
	if !facts.RankCurrent {
		if err := a.needRank(ctx, tx, judgement); err != nil {
			return 0, released, err
		}
		if !facts.RankFallback {
			line = line[:facts.RankRanked]
		}
	} else if facts.RankRefresh {
		a.askRank(ctx, rankAskOf(a.project, judgement))
	}
	if a.cap <= 0 {
		return 0, released, nil
	}
	waits := a.readWaits()
	if !facts.RankCurrent && !facts.RankFallback {
		waits.stop(judgement.line[facts.RankRanked:])
	}
	for {
		rule := facts.Rule.OrMain()
		held := record.HoldersOf(issues, slots)
		stopped, opened, resumed := false, false, false
		moves.round()
		for at, candidate := range line {
			issue := candidate.Issue
			place := at + 1
			if heldKeys(issue.Key) {
				moves.pass(candidate, place, record.PassedHeldKey)
				waits.stop(line[at:])
				stopped = true
				break
			}
			on := blockers.LineWaitsOn(rows, candidate)
			waits.reach(issue.Key, on)
			if len(on) > 0 {
				moves.pass(candidate, place, record.PassedWaits)
				continue
			}
			if candidate.WaitingOn != "" {
				moves.pass(candidate, place, record.PassedDeclaredWait)
				continue
			}
			takes := slotFor(candidate, facts)
			if reason := a.capHold(candidate, held, facts, gate); reason != "" {
				if reason == record.PassedFlow {
					if err := a.recordFlowHold(ctx, tx, gate.flow, issue, now); err != nil {
						return admitted, released, err
					}
				}
				if reason == record.PassedP0Bound {
					a.logOnCommit(ctx, P0BoundRefusalLine, "issue", issue.Key, "p0_holders", held.P0, "p0_bound", boundWords(gate.p0Bound),
						"other_holders", held.Capped, "cap", a.cap)
				}
				moves.pass(candidate, place, reason)
				continue
			}
			if candidate.Kind == record.LineAnswered {
				reason, err := workflow.Unresumable(ctx, a.store, tx, a.project, issue)
				if err != nil {
					return admitted, released, fmt.Errorf("check whether answered root %s can resume: %w", issue.Key, err)
				}
				if reason != "" {
					a.log.Warn("admission skips an answered root it may not resume", "issue", issue.Key, "reason", reason)
					moves.pass(candidate, place, record.PassedNotResumable)
					continue
				}
			}
			if candidate.Kind == record.LineQueuedRoot {
				project, err := claim.ProjectToken(a.project)
				if err != nil {
					return admitted, released, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
				}
				lifecycle, err := a.store.OpenTreeLifecycle(ctx, tx, project, issue.Tree, treelifecycle.AuthorityWorkflow)
				if err != nil {
					if errors.Is(err, treelifecycle.ErrCleanupReserved) {
						a.log.Info("admission waits for tree cleanup", "issue", issue.Key, "tree", issue.Tree)
						moves.pass(candidate, place, record.PassedTreeCleanup)
						continue
					}
					if errors.Is(err, treelifecycle.ErrAuthorityHeld) {
						a.log.Warn("admission waits for its tree's other authority", "issue", issue.Key, "tree", issue.Tree, "error", err)
						moves.pass(candidate, place, record.PassedOperatorTree)
						continue
					}
					return admitted, released, fmt.Errorf("open admission lifecycle of %s: %w", issue.Key, err)
				}
				if lifecycle.Created {
					if err := a.drawExperiments(ctx, tx, issue.Tree, config.ExperimentTree, time.Time{}); err != nil {
						return admitted, released, err
					}
				}
			}
			now := a.now()
			if err := a.openPromotedFlowRun(ctx, tx, gate.flow, candidate, now); err != nil {
				return admitted, released, err
			}
			if takes {
				slot, err := a.grantSlot(ctx, tx, issue, slots, now)
				if err != nil {
					return admitted, released, err
				}
				slots = append(slots, slot)
				held.Add(issue)
				a.logSlot(ctx, "taken", issue.Key, held.Total())
				moves.give(issue.Key, candidate.Kind, held.Total())
				if rule.StartsOutsideCap(issue) {
					a.logOnCommit(ctx, P0StartLine, "issue", issue.Key, "p0_holders", held.P0, "other_holders", held.Capped,
						"cap", a.cap, "p0_bound", boundWords(gate.p0Bound))
				}
			}
			switch candidate.Kind {
			case record.LineReturning:
				if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
					return admitted, released, err
				}
				a.logOnCommit(ctx, "admission gives a slot back to an issue whose work came back", "issue", issue.Key, "phase", issue.Phase)
			case record.LineWaitingOnIssue:
				a.logOnCommit(ctx, "admission gives a slot back to an issue whose wait ended", "issue", issue.Key, "phase", issue.Phase)
				resumed = true
			case record.LineAnswered:
				awaiting := issue.Awaiting
				writeInProgress := issue.Status == "todo"
				issue.OwnState, issue.Awaiting = record.IssueAdmitted, nil
				if writeInProgress {
					issue.Status = "in_progress"
				}
				issue.Ancestry = nil
				if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
				}
				if writeInProgress {
					if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
						return admitted, released, err
					}
				}
				if err := a.engine.ResumeAwaitedRoot(ctx, tx, issue, *awaiting); err != nil {
					return admitted, released, fmt.Errorf("resume %s after a person's answer: %w", issue.Key, err)
				}
				opened = opened || facts.Gates[issue.Tree].Open()
			case record.LineQueuedRoot:
				carriedSlot := candidate.Holds && issue.HandedOverFrom != "" && issue.Phase == phase.Implementing
				issue.Status = "in_progress"
				issue.Ancestry = nil
				issue.HandedOverFrom = ""
				if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
				}
				if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
					return admitted, released, err
				}
				if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
					return admitted, released, err
				}
				if !record.OnNextChange(issue) {
					if err := a.store.StartHandout(ctx, tx, issue.Key); err != nil {
						return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
					}
				}
				if err := a.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue), now); err != nil {
					return admitted, released, err
				}
				if err := a.engine.StartPromotedArchitect(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("start the architect of %s: %w", issue.Key, err)
				}
				if err := a.returnOwedMembers(ctx, tx, issue, issues, facts.OwedRows, carriedSlot, now, gate.flow); err != nil {
					return admitted, released, err
				}
				opened = opened || facts.Gates[issue.Tree].Open()
			case record.LineMemberRestart:
				root, found := record.IssueInLineRead(issues, facts, issue.Tree)
				if !found {
					return admitted, released, fmt.Errorf("restart member %s: tree root %s is missing from the admission line's read", issue.Key, issue.Tree)
				}
				if err := a.startMidPhaseMembers(ctx, tx, root, []record.Issue{issue}, facts.OwedRows, false, now,
					memberReturnPolicy{gate: gate.flow, ranked: true}); err != nil {
					return admitted, released, err
				}
			case record.LineFirstPhase:
				if err := a.engine.StartFirstPhase(ctx, tx, issue, rows[issue.Key].Blockers); err != nil {
					return admitted, released, err
				}
			}
			if err := blockers.AcceptMerges(ctx, tx, a.store, rows, issue); err != nil {
				return admitted, released, err
			}
			admitted++
		}
		if stopped || (!opened && !resumed) {
			break
		}
		if err := refreshLine(); err != nil {
			return admitted, released, err
		}
		judgement = a.judged(read, rows, facts, line, dropped)
		if !facts.RankCurrent {
			if err := a.needRank(ctx, tx, judgement); err != nil {
				return admitted, released, err
			}
			if !facts.RankFallback {
				line = line[:facts.RankRanked]
			}
		}
	}
	a.logWaits(ctx, waits)
	if err := a.resumeSlottedWorkers(ctx, tx, issues, slots, facts, floor); err != nil {
		return admitted, released, err
	}
	return admitted, released, nil
}

func (a *Admission) reread(ctx context.Context, tx pgx.Tx) ([]record.Issue, []record.Slot, record.LineFacts, error) {
	issues, err := a.liveIssues(ctx, tx)
	if err != nil {
		return nil, nil, record.LineFacts{}, fmt.Errorf("list admission issues: %w", err)
	}
	slots, err := a.store.Slots(ctx, tx)
	if err != nil {
		return nil, nil, record.LineFacts{}, fmt.Errorf("list admission slots: %w", err)
	}
	facts, err := a.lineFacts(ctx, tx, issues)
	return issues, slots, facts, err
}

func (a *Admission) lineFacts(ctx context.Context, tx pgx.Tx, issues []record.Issue) (record.LineFacts, error) {
	return record.ReadLineFactsUnder(ctx, tx, a.store, a.project, issues, a.engine.GatedSteps(), a.engine.SlotRule())
}

func slotFor(entry record.LineEntry, facts record.LineFacts) bool {
	return !entry.Holds && facts.KeepsSlot(entry.Issue)
}

func (a *Admission) capLets(entry record.LineEntry, held record.SlotHolders, facts record.LineFacts, gate passGate) bool {
	return a.capHold(entry, held, facts, gate) == ""
}

func (a *Admission) capHold(entry record.LineEntry, held record.SlotHolders, facts record.LineFacts, gate passGate) record.SlotPassedReason {
	if _, returns := facts.DeclaredWaitReturns[entry.Issue.Key]; returns && entry.Kind == record.LineWaitingOnIssue {
		return ""
	}
	if reason := gate.flow.hold(entry, gate.kind); reason != "" {
		return reason
	}
	if a.cap <= 0 {
		return record.PassedCap
	}
	if !slotFor(entry, facts) {
		return ""
	}
	rule := facts.Rule.OrMain()
	if rule.StartsOutsideCap(entry.Issue) {
		if gate.p0Bound == nil || held.P0 < *gate.p0Bound {
			return ""
		}
		return record.PassedP0Bound
	}
	capped := rule.CapCounted(held)
	if gate.bySignals {
		switch rule.SignalsLet(gate.kind, gate.snapshot, capped, a.cap) {
		case signals.Starts:
			return ""
		case signals.HeldByTick:
			return record.PassedTick
		case signals.HeldBySignal:
			return record.PassedSignal
		default:
			return record.PassedCap
		}
	}
	if capped < a.cap {
		return ""
	}
	return record.PassedCap
}

func (a *Admission) held(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, held := a.pending[key]
	return held
}

// HoldForCatchUp holds each of keys out of the decision whether it waits on a person until
// ReleaseCatchUp releases it: the daemon's boot holds every root its catch-up will read before the
// boot's own admission pass, so no root is decided on a record that has not yet applied what
// Dispatch recorded while the daemon was down.
func (a *Admission) HoldForCatchUp(keys ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.catchingUp == nil {
		a.catchingUp = make(map[string]struct{}, len(keys))
	}
	for _, key := range keys {
		a.catchingUp[key] = struct{}{}
	}
}

// ReleaseCatchUp ends key's catch-up hold, and owes the pass that decides it by itself: the owed
// count rises at once, the release being made outside any transaction, and the owed pass's timer
// is told, so the owed pass (intake.OwedPass) decides the root with no fact after the release.
// Until a pass that runs past the pause has seen the release (catchUpPassOwed), a fact whose pass
// the rule owes (oweWritten) owes one even where it wrote nothing, since a pass the pause stopped
// decided nothing of the root.
func (a *Admission) ReleaseCatchUp(key string) {
	a.mu.Lock()
	delete(a.catchingUp, key)
	a.catchUpReleases++
	a.owed++
	owed, timer := a.owed, a.owedTimer
	a.mu.Unlock()
	if timer != nil {
		timer.Owe(owed)
	}
}

// TreeCleanupConfirmed is intake.CleanupWaiter's: it owes the pass that admits a root waiting for
// its tree's cleanup (record.PassedTreeCleanup) or for the operator's close of a tree the operator
// opened under its key (record.PassedOperatorTree), as ReleaseCatchUp owes the pass that decides a
// released root. The cleanup confirms outside any fact (store.CleanupReservedTree, at the outbox's
// tree close or the operator's), so no fact's pass rule owes a pass for it, and without this owe
// the root would wait for whatever pass came next, a controller tick or an entry sweep up to a
// minute later. The confirmation writes the tree's lifecycle, a record admission reads, so the
// pass that pays the owe judges the block as the pass of a fact that wrote one does (owe).
func (a *Admission) TreeCleanupConfirmed() {
	a.owe(true)
}

// CatchUpHeld is every key the boot's catch-up still holds, in no order.
func (a *Admission) CatchUpHeld() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Collect(maps.Keys(a.catchingUp))
}

func (a *Admission) catchingUpFor(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, holding := a.catchingUp[key]
	return holding
}

func (a *Admission) tellChildrenFirst(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts) error {
	if len(facts.ChildWaits) == 0 {
		return nil
	}
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	now := a.now()
	for _, key := range slices.Sorted(maps.Keys(facts.ChildWaits)) {
		parent, recorded := byKey[key]
		if !recorded {
			continue
		}
		told, err := a.store.TellChildrenFirst(ctx, tx, key, parent.Tree, byKey[parent.Tree].TreeRun(), now)
		if err != nil {
			return err
		}
		if !told {
			continue
		}
		if err := a.enqueue(ctx, tx, key, workflow.ChildrenFirstNotice(facts.ChildWaits[key]), now); err != nil {
			return err
		}
		children := len(facts.ChildWaits[key].Open)
		a.logOnCommit(ctx, "admission: an issue waits for the Dispatch children under it", "issue", key,
			"tree", parent.Tree, "generation", parent.Generation, "children", children)
	}
	return nil
}

func (a *Admission) waitsForChildren(waits map[string]record.ChildWait, issue record.Issue) bool {
	_, waiting := waits[issue.Key]
	return waiting
}

func (a *Admission) unslotted(issue record.Issue, live map[string]struct{}, waits map[string]record.ChildWait) bool {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() || !record.InWorkflow(issue) || issue.AwaitingPerson() {
		return false
	}
	if issue.Phase == phase.Verifying || record.OnNextChange(issue) {
		return false
	}
	switch issue.Status {
	case "in_progress", "testing", "needs_review", "retro":
	default:
		return false
	}
	if _, running := live[issue.Key]; running {
		return false
	}
	if a.waitsForChildren(waits, issue) {
		return false
	}
	return true
}

func (a *Admission) releaseUnslotted(ctx context.Context, tx pgx.Tx, issues []record.Issue, live map[string]struct{},
	waits map[string]record.ChildWait, respectHolds bool,
) (bool, error) {
	released := false
	for _, issue := range issues {
		if respectHolds && a.held(issue.Key) {
			continue
		}
		why, awaiting, err := a.awaitingUnresumable(ctx, tx, issue)
		if err != nil {
			return released, fmt.Errorf("check whether awaiting root %s can resume: %w", issue.Key, err)
		}
		if !awaiting && !a.unslotted(issue, live, waits) {
			continue
		}
		reason := fmt.Sprintf("%s was %s, a status only a running tree has, while no tree of it runs: its lifecycle is not open, it waits in no line and on no person, so nothing would ever start it", issue.Key, issue.Status)
		if why != "" {
			reason = fmt.Sprintf("%s awaits a person, but %s", issue.Key, why)
		}
		if err := a.engine.LeaveUnslotted(ctx, tx, issue); err != nil {
			return released, fmt.Errorf("release unslotted root %s: %w", issue.Key, err)
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: released a root no tree of which runs and nothing would ever start", "issue", issue.Key, "status", issue.Status, "phase", issue.Phase, "generation", issue.Generation,
				"reason", reason)
		})
		released = true
	}
	return released, nil
}

func (a *Admission) awaitingUnresumable(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error) {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() || !record.InWorkflow(issue) || !issue.AwaitingPerson() {
		return "", false, nil
	}
	reason, err := workflow.Unresumable(ctx, a.store, tx, a.project, issue)
	return reason, reason != "", err
}

// Held reports whether any key currently waits on the Dispatch consumer reaching the stream
// position Reconcile captured for it. The intake consume loop calls it once per Dispatch message,
// outside any transaction, to decide whether a JetStream Info call and a synthetic position fact
// are worth their cost at all: once nothing is held, every later delivery is a lock check and
// nothing else.
func (a *Admission) Held() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending) > 0
}

// HoldsIssue reports whether a summary of key waits on the Dispatch consumer: a row of the issue
// newer than its record that admission applies at the release. The give-up replay asks it, and a
// replay of an event of such an issue waits for the release (intake.ReplayHeldError), since that
// event comes from outside the stream order the hold waits for.
func (a *Admission) HoldsIssue(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, held := a.pending[key]
	return held
}

// Target is the notification stream position Held's hold is waiting for: the highest target any
// currently deferred key was captured against. Zero while nothing is held. A boot-owned watchdog
// reads it to name what a long-lived hold is still waiting to reach.
func (a *Admission) Target() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.target
}

// Holds counts the times Reconcile has deferred keys into the hold since the daemon started: the
// boot's reconcile, and each recovery of a repository GitHub answered for again. A poller of the
// hold (the daemon's pollHoldRelease) folds it into what it applies, so a later hold, released by
// a position equal to an earlier hold's, is applied rather than taken for that earlier release.
func (a *Admission) Holds() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.holds
}

type heldSummary struct {
	summary intake.DispatchIssue
	stamp   uint64
}

func (a *Admission) holdDeferred(deferred map[string]intake.DispatchIssue, target int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, summary := range deferred {
		a.stamps++
		a.pending[key] = heldSummary{summary: summary, stamp: a.stamps}
	}
	a.holds++
	if target > a.target {
		a.target = target
	}
}

func (a *Admission) refreshHeldSummary(observation intake.DispatchIssue) {
	a.mu.Lock()
	defer a.mu.Unlock()
	hold, held := a.pending[observation.Key]
	if !held || observation.Seq <= hold.summary.Seq {
		return
	}
	createdAt := hold.summary.CreatedAt
	if createdAt.IsZero() {
		createdAt = observation.CreatedAt
	}
	a.stamps++
	a.pending[observation.Key] = heldSummary{summary: intake.DispatchIssue{
		Key: observation.Key, CreatedAt: createdAt, Seq: observation.Seq, Status: observation.Status, Title: observation.Title,
		Parent: observation.Parent, Rank: observation.Rank, Priority: observation.Priority, Resolved: observation.Resolved, HandedOver: observation.HandedOver,
		ResolvedRepo: observation.ResolvedRepo, Ancestry: observation.Ancestry,
	}, stamp: a.stamps}
}

func (a *operation) release(ctx context.Context, tx pgx.Tx, position intake.DispatchConsumerPosition) ([]string, error) {
	releasing := a.releasable(position)
	caughtUp := releasing != nil
	if caughtUp {
		issues, err := a.liveIssues(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("list admission issues: %w", err)
		}
		facts, err := a.lineFacts(ctx, tx, issues)
		if err != nil {
			return nil, err
		}
		live := record.LiveRoots(issues, facts)
		held := make([]intake.DispatchIssue, 0, len(releasing))
		for _, hold := range releasing {
			held = append(held, hold.summary)
		}
		slices.SortFunc(held, func(x, y intake.DispatchIssue) int { return cmp.Compare(x.Key, y.Key) })
		for _, summary := range parentsFirst(held) {
			outcome, err := a.applySummary(ctx, tx, summary, live, false)
			if err != nil {
				return nil, err
			}
			if outcome == summaryStale {
				key, listed := summary.Key, summary.Seq
				pg.OnCommit(ctx, func() {
					a.log.Info("admission: a held summary is older than an issue fact of the issue the daemon applied after it was held, so its release records nothing; that fact decided the issue",
						"issue", key, "listed", listed)
				})
			}
		}
	}
	var admitted int
	if caughtUp {
		pg.OnCommit(ctx, func() {
			a.log.Info("admission: the Dispatch consumer has caught up; releasing held roots",
				"count", len(releasing), "ack_floor", position.AckFloorStream, "idle", position.Idle, "admitted", admitted)
		})
	}
	admitted, returned, err := a.promoteHolds(ctx, tx, !caughtUp, signals.PassEvent)
	if err != nil {
		return nil, err
	}
	if !caughtUp {
		return returned, nil
	}
	pg.OnCommit(ctx, func() { a.clearReleased(releasing) })
	return returned, nil
}

func (a *Admission) releasable(position intake.DispatchConsumerPosition) map[string]heldSummary {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 || !position.Reached(a.target) {
		return nil
	}
	return maps.Clone(a.pending)
}

func (a *Admission) clearReleased(releasing map[string]heldSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, applied := range releasing {
		if a.pending[key].stamp == applied.stamp {
			delete(a.pending, key)
			a.stamps++
		}
	}
}

func (a *Admission) markSlotWaits(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	rows map[string]blockers.Row, facts record.LineFacts,
) error {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	for _, slot := range record.OwnSlots(issues, slots) {
		waits := len(blockers.KeptWaits(rows, byKey[slot.Issue], facts)) > 0
		if waits == (slot.WaitsSince != nil) {
			continue
		}
		if err := a.store.MarkSlotWait(ctx, tx, slot.Issue, waits, a.now()); err != nil {
			return err
		}
	}
	return nil
}

func (a *Admission) returnOwedMembers(ctx context.Context, tx pgx.Tx, root record.Issue, issues []record.Issue,
	owedRows []record.OwedStart, carriedSlot bool, now time.Time, gate *flowPassGate,
) error {
	if err := a.startMidPhaseMembers(ctx, tx, root, issues, owedRows, carriedSlot, now, memberReturnPolicy{gate: gate}); err != nil {
		return err
	}
	if err := a.reenterStrandedChildren(ctx, tx, root, issues); err != nil {
		return err
	}
	if !root.MembersOwed {
		return nil
	}
	return a.store.ClearMembersOwed(ctx, tx, root.Key)
}

func returnsMembersThisPass(root record.Issue, facts record.LineFacts, held func(string) bool) bool {
	return record.MembersReturnOwed(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) && !held(root.Key)
}

func startsMembersThisPass(root record.Issue, facts record.LineFacts, held func(string) bool, slotted map[string]struct{}) bool {
	_, holds := slotted[root.Key]
	return returnsMembersThisPass(root, facts, held) && !promotedByEarlierRelease(root, holds)
}

func slottedIssues(slots []record.Slot) map[string]struct{} {
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	return slotted
}

func (a *Admission) returnMembersOfRunningTrees(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, heldKeys func(string) bool, gate *flowPassGate,
) (bool, error) {
	slotted := slottedIssues(slots)
	wrote := false
	for _, root := range issues {
		if !returnsMembersThisPass(root, facts, heldKeys) {
			continue
		}
		wrote = true
		if !startsMembersThisPass(root, facts, heldKeys, slotted) {
			if err := a.store.ClearMembersOwed(ctx, tx, root.Key); err != nil {
				return wrote, err
			}
			a.logOnCommit(ctx, "admission clears the members' return an earlier release's promotion already made",
				"issue", root.Key, "generation", root.Generation)
			continue
		}
		if err := a.openAdmissionFlowRun(ctx, tx, gate, root, a.now(), false); err != nil {
			return wrote, err
		}
		if err := a.returnOwedMembers(ctx, tx, root, issues, facts.OwedRows, false, a.now(), gate); err != nil {
			return wrote, err
		}
		a.logOnCommit(ctx, "admission brings back the members of a re-admitted tree that runs before its promotion",
			"issue", root.Key, "generation", root.Generation)
	}
	return wrote, nil
}

func promotedByEarlierRelease(root record.Issue, holds bool) bool {
	return holds || root.ReleasedForWaitAt != nil || (root.HandedOverFrom == "" && record.StandsAt(root) != phase.Admitted)
}

func (a *Admission) startMidPhaseMembers(ctx context.Context, tx pgx.Tx, root record.Issue, issues []record.Issue,
	owedRows []record.OwedStart, carriedSlot bool, now time.Time, policy memberReturnPolicy,
) error {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return err
	}
	if !policy.ranked && root.Phase == phase.Held && root.Hold != nil {
		notice, err := workflow.HeldNotice(ctx, a.store, tx, root)
		if err != nil {
			return err
		}
		if err := a.enqueue(ctx, tx, root.Key, notice, now); err != nil {
			return err
		}
	}
	type roleToken struct {
		role  claim.Role
		token claim.Token
	}
	type midPhaseMember struct {
		issue       record.Issue
		owners      []workflow.OpenStepWorker
		roles       []roleToken
		carriedSlot bool
	}
	var members []midPhaseMember
	var keys []record.RoleRunKey
	var stepIssues []record.Issue
	for _, member := range issues {
		if member.Key != root.Key && member.Tree == root.Tree && !record.OutOfWorkflow(member.Status) &&
			len(workflow.OpenStepsOf(member)) > 0 {
			stepIssues = append(stepIssues, member)
		}
	}
	if !record.OutOfWorkflow(root.Status) && len(workflow.OpenStepsOf(root)) > 0 {
		stepIssues = append(stepIssues, root)
	}
	steps, err := a.readSteps(ctx, tx, stepIssues)
	if err != nil {
		return err
	}
	walk := func(member record.Issue, carried bool) error {
		if member.Tree != root.Tree || record.OutOfWorkflow(member.Status) {
			return nil
		}
		if member.Phase == phase.Admitted {
			return nil
		}
		if member.Phase == phase.AwaitingChildren {
			members = append(members, midPhaseMember{issue: member})
			return nil
		}
		var owners []workflow.OpenStepWorker
		if len(workflow.OpenStepsOf(member)) > 0 {
			finished, err := workflow.PhaseFinished(ctx, a.store, a.engine.RepositoryRenames(), tx, member)
			if err != nil {
				return err
			}
			if !finished {
				owners, err = workflow.OpenStepWorkers(member, steps.plans[member.Key], steps.rows[member.Key], steps.runs)
				if err != nil {
					return err
				}
			}
		}
		standing := midPhaseMember{issue: member, owners: owners, carriedSlot: carried}
		ownerClaims := make(map[claim.Token]bool, len(owners))
		for _, owner := range owners {
			ownerClaims[owner.Token] = true
			keys = append(keys, record.RunKey(owner.Token, member, owner.Step.Role))
		}
		stored, err := a.store.IssueClaims(ctx, tx, project, member.Key)
		if err != nil {
			return err
		}
		for _, c := range stored {
			if ownerClaims[c.Token] || claim.IsTreeArchitect(c.Role, member.Key, member.Tree) {
				continue
			}
			standing.roles = append(standing.roles, roleToken{role: c.Role, token: c.Token})
			keys = append(keys, record.RunKey(c.Token, member, c.Role))
		}
		rank := func(r claim.Role) int {
			if i := slices.Index(claim.Roles, r); i >= 0 {
				return i
			}
			return len(claim.Roles)
		}
		slices.SortStableFunc(standing.roles, func(x, y roleToken) int {
			return cmp.Or(cmp.Compare(rank(x.role), rank(y.role)), cmp.Compare(string(x.role), string(y.role)), cmp.Compare(x.token, y.token))
		})
		members = append(members, standing)
		return nil
	}
	for _, member := range issues {
		if member.Key == root.Key {
			continue
		}
		if err := walk(member, false); err != nil {
			return err
		}
	}
	if !policy.ranked {
		if err := walk(root, carriedSlot); err != nil {
			return err
		}
	}
	var runs map[claim.Token]record.RoleRun
	if len(keys) > 0 {
		read, err := a.store.RoleRuns(ctx, tx, keys)
		if err != nil {
			return err
		}
		runs = read
	}
	owed := owedStartsByIssue(owedRows)
	for _, standing := range members {
		member := standing.issue
		if !policy.ranked && member.Key != root.Key {
			if member.FlowRestartOwed {
				continue
			}
			if policy.gate.ranksMemberRestart(member) && slices.ContainsFunc(standing.owners, func(owner workflow.OpenStepWorker) bool {
				return workflow.StartFor(runs[owner.Token], root, member.GenerationOf("start", owner.Step.Role), owner.Step.Phase)
			}) {
				if err := a.store.SetFlowRestartOwed(ctx, tx, member.Key, true); err != nil {
					return err
				}
				continue
			}
		}
		if member.Key != root.Key {
			if err := a.enqueue(ctx, tx, member.Key, record.IssueBranchOf(member), now); err != nil {
				return err
			}
		}
		var held, started bool
		var err error
		for _, owner := range standing.owners {
			if held || !workflow.StartFor(runs[owner.Token], root, member.GenerationOf("start", owner.Step.Role), owner.Step.Phase) {
				continue
			}
			started = true
			if held, err = a.engine.StartPromotedWorker(ctx, tx, owner.Scope, owner.Step.Role, standing.carriedSlot, root.Readmitted()); err != nil {
				return err
			}
		}
		if !started {
			held, err = a.engine.StopPromotedWorker(ctx, tx, member, owed[member.Key])
		}
		if err != nil {
			return err
		}
		if started {
			if err := a.openAdmissionFlowRun(ctx, tx, policy.gate, member, now, standing.carriedSlot); err != nil {
				return err
			}
		}
		if held {
			continue
		}
		if err := a.engine.StartStepRecord(ctx, tx, member); err != nil {
			return err
		}
		var open []record.Run
		readOpen := false
		for _, other := range standing.roles {
			if runs[other.token].Claim == nil {
				continue
			}
			named, err := record.SuperviseClaimNamed(project, member.Key, other.role, other.token)
			if err != nil {
				return err
			}
			if !readOpen {
				if open, err = a.store.OpenRuns(ctx, tx, []string{member.Key}); err != nil {
					return err
				}
				readOpen = true
			}
			start := record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: other.role, Claim: named,
				Generation: member.GenerationOf("start", other.role), Readmission: root.Readmitted()}
			start.Phase = standingRunPhase(open, member, other.token, start.Generation)
			if !workflow.StartFor(runs[other.token], root, start.Generation, start.Phase) {
				continue
			}
			if err := a.enqueue(ctx, tx, member.Key, start, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func standingRunPhase(open []record.Run, member record.Issue, token claim.Token, generation uint64) phase.Phase {
	stands := record.StandsAt(member)
	if member.Phase != stands {
		return ""
	}
	for _, run := range open {
		if run.Claim != token || run.Ref.Generation() != generation {
			continue
		}
		if at, ok := run.Phase(); !ok || at != stands {
			continue
		}
		if slices.ContainsFunc(member.Running, func(step record.RunningStep) bool {
			return !step.Held && step.Place.StepPlace(step.Task) == run.Ref.Place()
		}) {
			return stands
		}
	}
	return ""
}

type owedEntryRole struct {
	Issue record.Issue
	Role  claim.Role
	Entry int64
	Run   record.Run
	Row   record.PhaseRow
	Step  record.RunningStep
	Send  entrySend
	Given int64
}

type entrySend int

const (
	sendPhaseEntry entrySend = iota
	resendArchitectStart
	raiseArchitectEntry
)

// OwesEntryWork is whether the entry sweep's own pass would do anything for the project, read as
// every admission pass reads the project (reread) and answered by the two selections that pass
// itself acts on: a role owed the work of the entry it stands on, a phase worker's on its step's
// open run and a root architect's on its phases row (owedEntryRoles), and an
// arm of the stall reading that holds for a root architect the selection holds (readSlotHolders
// names the three kinds of root it holds), that no mark has told the controller yet, while a
// controller is registered to be told (architectStalls, record.Store.ArchitectStallsUntold,
// wakeStalledArchitects). It writes nothing, so
// the entry sweep's gate (internal/daemon's applyEntrySweep) asks it in a read-only transaction
// of its own, before any fact. The answer is a yes or a no rather than the selection, so no
// caller outside this package depends on the shape of a row the pass reads. A root architect the
// selection names is owed exactly as a phase worker is, so the gate opens for it as it opens for
// any other role.
//
// The arms are read only where nothing is owed, and then they are exactly the arms the pass
// reads: that pass reads them after its sends, and a pass with nothing owed sends nothing. A
// stalled architect is owed nothing the pass sends, so a gate that read no arm would answer no
// for every stall, and a quiet project's controller would hear of the stall only at the next fact
// of the project, which can be its own hourly tick. The gate reads the project's pause once,
// before anything else, and that read gives the arms their floor (readStallFloor). Past it the
// arms add, after a pause, one read of the launches the pause held for architects
// (readPauseLetOuts), and two statements, the read of the controller's registration and the read
// of their marks, only where an arm holds: the one arm that reads the record for a root itself
// (architectTookNothing) reads it only for a root its own terms already hold. While no
// controller is registered the pass tells nobody of a stall (wakeStalledArchitects), so the gate
// answers no for a stall alone then: a gate that answered yes would apply a fact a minute for as
// long as no controller runs, each one a processed event that nothing prunes.
//
// A paused project owes nothing here (decision 11 of dispatch://INFRA-3759): the pass promotes
// nothing while the pause stands (promoteHolds), so a fact the gate let through would do nothing,
// one a minute for as long as the pause lasts. The resume applies a pass of its own, and the sweep
// after it asks again.
func (a *Admission) OwesEntryWork(ctx context.Context, tx pgx.Tx) (bool, error) {
	floor, paused, err := a.readStallFloor(ctx, tx)
	if err != nil || paused {
		return false, err
	}
	issues, slots, facts, err := a.reread(ctx, tx)
	if err != nil {
		return false, err
	}
	owed, read, err := a.owedEntryRoles(ctx, tx, issues, slots, facts)
	if err != nil {
		return false, err
	}
	if len(owed) > 0 {
		return true, nil
	}
	stalls, err := a.architectStalls(ctx, tx, read, facts, floor, nil)
	if err != nil || len(stalls) == 0 {
		return false, err
	}
	session, err := a.store.ControllerSession(ctx, tx, a.project)
	if err != nil || session == "" {
		return false, err
	}
	return a.store.ArchitectStallsUntold(ctx, tx, stallMarks(stalls))
}

func (a *Admission) owedEntryRoles(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
) ([]owedEntryRole, slotReading, error) {
	read, err := a.readSlotHolders(ctx, tx, issues, slots, facts, "")
	if err != nil {
		return nil, slotReading{}, err
	}
	owed, err := a.owedOf(ctx, tx, read)
	return owed, read, err
}

type slotHolder struct {
	phaseWorker
	admittedAt time.Time
}

type slotReading struct {
	holders    []slotHolder
	runs       map[claim.Token]record.RoleRun
	architects map[string]record.PhaseEntry
}

func (a *Admission) readSlotHolders(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, architectOf string,
) (slotReading, error) {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return slotReading{}, err
	}
	var read slotReading
	type candidate struct {
		issue         record.Issue
		admittedAt    time.Time
		architectOnly bool
	}
	var candidates []candidate
	seen := make(map[string]struct{}, len(slots))
	take := func(issue record.Issue, admittedAt time.Time) {
		if _, already := seen[issue.Key]; already {
			return
		}
		seen[issue.Key] = struct{}{}
		candidates = append(candidates, candidate{issue: issue, admittedAt: admittedAt})
	}
	for _, slot := range slots {
		if issue, recorded := byKey[slot.Issue]; recorded {
			take(issue, slot.AdmittedAt)
		}
	}
	for _, issue := range issues {
		if !facts.InSlotlessPhase(issue) || !record.InWorkflow(issue) {
			continue
		}
		root, rooted := byKey[issue.Tree]
		if !rooted || !record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
			continue
		}
		take(issue, time.Time{})
	}
	for _, issue := range issues {
		if issue.ReleasedForWaitAt == nil || !record.InWorkflow(issue) {
			continue
		}
		if _, already := seen[issue.Key]; already {
			continue
		}
		if _, selected := a.rootArchitectOf(project, issue); !selected || !record.TreeRuns(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			continue
		}
		seen[issue.Key] = struct{}{}
		candidates = append(candidates, candidate{issue: issue, architectOnly: true})
	}
	if architectOf != "" {
		candidates = slices.DeleteFunc(candidates, func(c candidate) bool { return c.issue.Key != architectOf })
	}
	weighed := make([]string, 0, len(candidates))
	for _, c := range candidates {
		weighed = append(weighed, c.issue.Key)
	}
	if read.architects, err = a.store.ArchitectEntries(ctx, tx, weighed); err != nil {
		return slotReading{}, fmt.Errorf("read the architect entries of %d slot holders: %w", len(weighed), err)
	}
	var open []record.Run
	if architectOf == "" {
		if open, err = a.store.OpenRuns(ctx, tx, weighed); err != nil {
			return slotReading{}, fmt.Errorf("read the open runs of %d slot holders: %w", len(weighed), err)
		}
	}
	var keys []record.RoleRunKey
	hold := func(held phaseWorker, admittedAt time.Time) {
		read.holders = append(read.holders, slotHolder{phaseWorker: held, admittedAt: admittedAt})
		keys = append(keys, record.RunKey(held.token, held.issue, held.role))
	}
	for _, c := range candidates {
		if !c.architectOnly && architectOf == "" {
			if root, ok := phaseWorkerRoot(c.issue, byKey, facts); ok {
				for _, worker := range a.phaseWorkersOf(project, c.issue, root, open) {
					hold(worker, c.admittedAt)
				}
			}
		}
		if architect, selected := a.rootArchitectOf(project, c.issue); selected {
			hold(architect, c.admittedAt)
		}
	}
	if len(keys) == 0 {
		return read, nil
	}
	if read.runs, err = a.store.RoleRuns(ctx, tx, keys); err != nil {
		return slotReading{}, err
	}
	return read, nil
}

func (a *Admission) owedOf(ctx context.Context, tx pgx.Tx, read slotReading) ([]owedEntryRole, error) {
	var owed []owedEntryRole
	for _, held := range read.holders {
		run := read.runs[held.token]
		entry := record.PhaseEntry{Entry: held.run.Entry.Entry, RaisedAt: held.run.StartedAt}
		current := held.step.Phase
		send := sendPhaseEntry
		if held.role == claim.RoleArchitect {
			entry, current = read.architects[held.issue.Key], held.issue.Phase
			send = resendArchitectStart
			if entry.Entry == 0 && run.Claim != nil {
				send = raiseArchitectEntry
			}
		}
		if send != raiseArchitectEntry && !workflow.OwedEntry(run, held.root, held.role, entry.Entry) {
			continue
		}
		if c := run.Claim; c != nil && c.Pending != nil && c.Pending.StillWorked(held.issue.GenerationOf("start", held.role), current, c.State) {
			continue
		}

		if c := run.Claim; c != nil && c.State == supervise.StateSuspended && c.SuspendedBy.Holds() {
			continue
		}
		if c := run.Claim; c != nil && c.State == supervise.StateRetired {
			continue
		}
		if held.role == claim.RoleArchitect {
			reached, err := a.architectReached(ctx, tx, held.issue, entry, run)
			if err != nil {
				return nil, err
			}
			if !reached {
				continue
			}
		}
		role := owedEntryRole{Issue: held.issue, Role: held.role, Entry: entry.Entry, Run: held.run, Step: held.step, Send: send, Given: workflow.GivenEntry(run, held.role)}
		if held.role == claim.RoleArchitect {
			rows, err := a.store.Phases(ctx, tx, held.issue.Key)
			if err != nil {
				return nil, fmt.Errorf("read the phase rows of %s: %w", held.issue.Key, err)
			}
			role.Row = record.ArchitectRow(rows)
		}
		owed = append(owed, role)
	}
	return owed, nil
}

func (a *Admission) architectReached(ctx context.Context, tx pgx.Tx, root record.Issue, entry record.PhaseEntry,
	run record.RoleRun,
) (bool, error) {
	if _, pending := workflow.ArchitectStartPending(root, entry.Entry, run); pending {
		return false, nil
	}
	return a.architectServed(ctx, tx, root, entry, run)
}

func (a *Admission) architectServed(ctx context.Context, tx pgx.Tx, root record.Issue, entry record.PhaseEntry,
	run record.RoleRun,
) (bool, error) {
	if !workflow.ArchitectHearsSlotted(root) {
		return false, nil
	}
	reached, err := workflow.ArchitectAtWork(ctx, tx, a.store, root, entry, run)
	if err != nil {
		return false, fmt.Errorf("read whether the architect of %s is the role at work there: %w", root.Key, err)
	}
	return reached, nil
}

func (a *Admission) resumeSlottedWorkers(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, floor stallFloor,
) error {
	owed, read, err := a.owedEntryRoles(ctx, tx, issues, slots, facts)
	if err != nil {
		return err
	}
	var sent map[string]bool
	startedArchitect := func(root string) {
		if sent == nil {
			sent = map[string]bool{}
		}
		sent[root] = true
	}
	for _, role := range owed {
		current := role.Step.Phase
		if role.Role == claim.RoleArchitect {
			current = role.Issue.Phase
		}
		behind := func() {
			a.log.Warn("admission: a role was behind the entry it stands on, so that entry's work is sent again",
				"issue", role.Issue.Key, "role", role.Role, "phase", current, "entry", role.Entry, "given", role.Given)
		}
		switch role.Send {
		case raiseArchitectEntry:
			if err := a.engine.StartArchitect(ctx, tx, role.Issue); err != nil {
				return fmt.Errorf("raise the phase entry of the architect of slotted root %s: %w", role.Issue.Key, err)
			}
			startedArchitect(role.Issue.Key)
			pg.OnCommit(ctx, func() {
				a.log.Warn("admission: a root architect's phases row named no entry, so the pass raised one and sent its work",
					"issue", role.Issue.Key, "role", role.Role, "phase", role.Issue.Phase, "given", role.Given)
			})
		case resendArchitectStart:
			if err := a.engine.SendArchitectStart(ctx, tx, role.Issue, role.Row); err != nil {
				return fmt.Errorf("start the architect of slotted root %s again: %w", role.Issue.Key, err)
			}
			startedArchitect(role.Issue.Key)
			pg.OnCommit(ctx, behind)
		case sendPhaseEntry:
			scope, err := a.engine.ScopeOfStep(ctx, tx, role.Issue, role.Step)
			if err != nil {
				return err
			}
			if err := a.engine.SendOwedEntry(ctx, tx, scope, role.Role, role.Run); err != nil {
				return fmt.Errorf("start the worker of slotted issue %s again: %w", role.Issue.Key, err)
			}
			pg.OnCommit(ctx, behind)
		}
	}
	stalls, err := a.architectStalls(ctx, tx, read, facts, floor, sent)
	if err != nil {
		return err
	}
	return a.wakeStalledArchitects(ctx, tx, stalls)
}

func (a *operation) convergeEntries(ctx context.Context, tx pgx.Tx) error {
	floor, paused, err := a.readStallFloor(ctx, tx)
	if err != nil || paused {
		return err
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return err
	}
	a.last = &passJudgement{passRead: read}
	return a.resumeSlottedWorkers(ctx, tx, read.issues, read.slots, read.facts, floor)
}

func (a *Admission) finishFencedStarts(ctx context.Context, tx pgx.Tx, issues []record.Issue, facts record.LineFacts) (bool, error) {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	finished := false
	finishOwed := func(owed record.OwedStart) error {
		if err := a.store.FinishOutbox(ctx, tx, owed.ID, owed.LeaseToken); err != nil {
			return fmt.Errorf("finish the start %s owed a worker it can no longer reach: %w", owed.Issue, err)
		}
		if err := a.engine.OwedStartFinished(ctx, tx, owed); err != nil {
			return err
		}
		finished = true
		return nil
	}
	finishPast := func(owed record.OwedStart) error {
		if err := finishOwed(owed); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Info("admission: finished a held start whose issue has moved past it", "issue", owed.Issue, "row", owed.ID,
				"role", owed.Role, "phase", owed.Phase, "generation", owed.Generation)
		})
		return nil
	}
	kept := make([]record.OwedStart, 0, len(facts.OwedRows))
	var moved []record.OwedStart
	tokens := make([]claim.Token, 0, len(facts.OwedRows))
	for _, owed := range facts.OwedRows {
		issue, recorded := byKey[owed.Issue]
		root, rooted := byKey[issue.Tree]
		runs := recorded && rooted && !record.OutOfWorkflow(issue.Status) && !root.Lingers() && owed.Generation == issue.Generation
		if runs && owed.Stands {
			kept = append(kept, owed)
			tokens = append(tokens, owed.Claim)
			continue
		}
		if runs && owed.Phase != "" {
			moved = append(moved, owed)
			tokens = append(tokens, owed.Claim)
			continue
		}
		if recorded && rooted && record.InWorkflow(issue) && owed.Generation != issue.GenerationOf("start", owed.Role) &&
			claim.IsTreeRoot(root.Key, root.Tree) && record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
			moved = append(moved, owed)
			tokens = append(tokens, owed.Claim)
			continue
		}
		if err := finishPast(owed); err != nil {
			return finished, err
		}
	}
	if len(tokens) == 0 {
		return finished, nil
	}
	held, err := a.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return finished, err
	}
	if len(moved) > 0 {
		project, err := claim.ProjectToken(a.project)
		if err != nil {
			return finished, err
		}
		for _, owed := range moved {
			if !held[owed.Claim].ProjectReleased() {
				if err := finishPast(owed); err != nil {
					return finished, err
				}
				continue
			}
			named, err := record.SuperviseClaimNamed(project, owed.Issue, owed.Role, owed.Claim)
			if err != nil {
				return finished, err
			}
			if err := finishOwed(owed); err != nil {
				return finished, err
			}
			issue := byKey[owed.Issue]
			if err := a.enqueue(ctx, tx, owed.Issue, record.ReleaseStoppedStart(issue.Tree, owed.Role, named, issue.GenerationOf("start", owed.Role)), a.now()); err != nil {
				return finished, err
			}
			pg.OnCommit(ctx, func() {
				a.log.Info("admission: a held start whose issue has moved past it starts the claim the project release stopped with no task",
					"issue", owed.Issue, "row", owed.ID, "role", owed.Role, "phase", owed.Phase, "generation", owed.Generation)
			})
		}
	}
	for _, owed := range kept {
		if !stopOutlivedStart(held[owed.Claim], owed) {
			continue
		}
		if err := a.store.FinishOutbox(ctx, tx, owed.ID, owed.LeaseToken); err != nil {
			return finished, fmt.Errorf("finish the start %s owed a stopped worker: %w", owed.Issue, err)
		}
		if err := a.engine.OwedStartFinished(ctx, tx, owed); err != nil {
			return finished, err
		}
		finished = true
		pg.OnCommit(ctx, func() {
			a.log.Info("admission: finished a held start owed a stopped worker", "issue", owed.Issue,
				"row", owed.ID, "role", owed.Role, "phase", owed.Phase, "generation", owed.Generation)
		})
	}
	return finished, nil
}

func stopOutlivedStart(held *record.RoleClaim, owed record.OwedStart) bool {
	if held == nil || held.State != supervise.StateRetired {
		return false
	}
	if owed.WriteMark > held.RetiredAtWriteMark {
		return false
	}
	if p := held.Pending; p != nil && p.StillWorked(owed.Generation, owed.Phase, held.State) {
		return false
	}
	return true
}

func (a *Admission) reenterStrandedChildren(ctx context.Context, tx pgx.Tx, candidate record.Issue, issues []record.Issue) error {
	for _, child := range issues {
		if child.Key == candidate.Key || child.Tree != candidate.Tree {
			continue
		}
		if child.Status != "todo" || child.Phase != phase.Done {
			continue
		}
		request := workflow.RecordedRequest(child)
		route, err := a.engine.RouteRequest(ctx, tx, child, request)
		if err != nil {
			return fmt.Errorf("route the request of stranded child %s: %w", child.Key, err)
		}
		switch route {
		case workflow.RequestWaits:
			continue
		case workflow.RequestStartsChange:
			if _, err := a.engine.StartRequestedChange(ctx, tx, child.Key, request, workflow.ChangeInPlace(child)); err != nil {
				return fmt.Errorf("start the next change of stranded child %s: %w", child.Key, err)
			}
			continue
		}
		if err := a.engine.ReenterChild(ctx, tx, child, workflow.RecordedFact(child)); err != nil {
			return fmt.Errorf("re-enter stranded child %s: %w", child.Key, err)
		}
	}
	return nil
}

func (a *Admission) enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload, now time.Time) error {
	row, err := record.NewOutboxRow(issue, payload, now)
	if err != nil {
		return fmt.Errorf("build %s outbox row for %s: %w", payload.OutboxKind(), issue, err)
	}
	if err := a.store.Enqueue(ctx, tx, row); err != nil {
		return fmt.Errorf("enqueue %s outbox row for %s: %w", payload.OutboxKind(), issue, err)
	}
	return nil
}

func nextSlotIndex(slots []record.Slot) int {
	used := make(map[int]struct{}, len(slots))
	for _, slot := range slots {
		used[slot.Index] = struct{}{}
	}
	for index := 0; ; index++ {
		if _, present := used[index]; !present {
			return index
		}
	}
}

func sameParent(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
