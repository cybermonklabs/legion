package admit

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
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
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type Admission struct {
	store             record.Store
	engine            *workflow.Engine
	cap               int
	project           string
	log               *slog.Logger
	now               func() time.Time
	stalledTreeNotice time.Duration
	rank              rankReads
	experiments       []config.Experiment
	taskReader        func(string)
	taskWaitFacts     sync.Map
	taskAdmission     func(context.Context, string) (dispatch.WorkflowSnapshot, error)
	taskAdmissionOwed func(string)
	boundReopenRetry  func(string, time.Time)
	taskWorkNeedsSlot func(context.Context, dispatch.WorkflowSnapshot) (bool, error)
	taskWaitOwned     func(context.Context, dispatch.WorkflowSnapshot) (bool, error)
	taskGrantCurrent  func(context.Context, record.SlotReservation) (int64, error)
	judgedTaskReads   atomic.Pointer[map[string]taskAdmissionRead]

	mu                             sync.Mutex
	pending                        map[string]heldSummary
	retainedListings               map[string]heldSummary
	retainedFailures               map[string]int
	stamps                         uint64
	barrier                        intake.RecoveryBarrier
	holds                          uint64
	catchingUp                     map[string]struct{}
	catchUpReleases, catchUpPassed uint64

	rereadsAsked, rereadsMade uint64

	owed, paid   uint64
	owedByWrite  uint64
	owedByRepair uint64
	lastPass     PassReport
	unsettled    PassReport
	leftQueued   []string
	owedTimer    OwedPassTimer

	answeredReadFailures map[string]int
	answeredReadArmed    bool
	answeredReadAfter    func(time.Duration, func())

	waitsLogged map[string][]string
	waitsPass   uint64

	unclassifiedLogged map[string]uint64

	p0Configured *int

	signalRead func(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error)

	lingerWake     func(pass uint64, deadline time.Time)
	listingDropped func(keys []string)
	passes         atomic.Uint64
}

type operation struct {
	*Admission
	fact              factRun
	last              *passJudgement
	pendingRank       intake.Fact
	rankedStarting    []string
	rankNeedsTaskRead bool
	unadopted         []string
}

func (a *Admission) UseStalledTreeNotice(bound time.Duration) {
	a.stalledTreeNotice = bound
}

func (a *Admission) UseLingerWake(wake func(pass uint64, deadline time.Time)) {
	a.lingerWake = wake
}

// UseRetainedListingDrop tells dropped, after the commit, the issues whose retained listings a pass dropped at
// retainedListingTries failures in a row, so the daemon can list them again.
func (a *Admission) UseRetainedListingDrop(dropped func(keys []string)) {
	a.listingDropped = dropped
}

func (a *Admission) UseTaskReader(read func(string)) {
	a.taskReader = read
}

func (a *Admission) UseTaskAdmission(read func(context.Context, string) (dispatch.WorkflowSnapshot, error), owe func(string)) {
	a.taskAdmission, a.taskAdmissionOwed = read, owe
}

func (a *Admission) UseTaskWorkReadiness(read func(context.Context, dispatch.WorkflowSnapshot) (bool, error)) {
	a.taskWorkNeedsSlot = read
}

func (a *Admission) UseTaskWaitOwnership(read func(context.Context, dispatch.WorkflowSnapshot) (bool, error)) {
	a.taskWaitOwned = read
}

func (a *Admission) UseTaskGrantFence(check func(context.Context, record.SlotReservation) (int64, error)) {
	a.taskGrantCurrent = check
}

func (a *Admission) readsTaskAdmission(candidate record.LineEntry) bool {
	return a.taskAdmission != nil &&
		(candidate.Kind == record.LineQueuedRoot || candidate.Kind == record.LineFirstPhase ||
			candidate.Kind == record.LineWaitingOnIssue || candidate.Kind == record.LineAnswered || candidate.ReadyTaskWork)
}

type taskAdmissionReadKey struct{}

type taskAdmissionRead struct {
	facts            dispatch.WorkflowAdmission
	visibleBlockers  []string
	revision         int64
	status           string
	open             bool
	parent           string
	boundParent      string
	readyTaskWork    bool
	ownsStandingWait bool
	waitKnown        bool
	positionalPlan   bool
	approved         bool
	entryPlan        *dispatch.WorkflowPlan
	canResumeInSlot  bool
	rereadsAsked     uint64
	err              error
}

func (r taskAdmissionRead) fromOlderWire() bool {
	return dispatch.NoRouteAtV2(r.err) || r.err == nil && r.positionalPlan
}

// TaskBoundParent returns the issue that assigns this open issue to one of its tasks.
func TaskBoundParent(snapshot dispatch.WorkflowSnapshot) string {
	if snapshot.Open && snapshot.Parent != nil && snapshot.Parent.TaskKey != "" {
		return snapshot.Parent.Issue
	}
	return ""
}

// ReadTaskAdmission gets Dispatch's answers before the admission transaction takes its lock.
func (a *Admission) ReadTaskAdmission(ctx context.Context, keys []string) context.Context {
	if a.taskAdmission == nil {
		return ctx
	}
	previous, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	readings := make(map[string]taskAdmissionRead, len(previous)+len(keys))
	maps.Copy(readings, previous)
	a.mu.Lock()
	rereadsAsked := a.rereadsAsked
	a.mu.Unlock()
	for _, key := range keys {
		snapshot, err := a.taskAdmission(ctx, key)
		if err == nil && (snapshot.Issue != key || snapshot.Project != a.project) {
			err = fmt.Errorf("received workflow of %s in %s for %s in %s", snapshot.Issue, snapshot.Project, key, a.project)
		}
		var parent, boundParent string
		if err == nil {
			boundParent = TaskBoundParent(snapshot)
			if snapshot.Status == "todo" {
				parent = boundParent
			}
		}
		var readyTaskWork bool
		if err == nil && snapshot.Open && snapshot.Labeled && snapshot.Admission.Eligible &&
			dispatch.ActiveStatus(snapshot.Status) && len(snapshot.Tasks) != 0 && a.taskWorkNeedsSlot != nil {
			ready, readinessErr := a.taskWorkNeedsSlot(ctx, snapshot)
			if readinessErr != nil {
				a.log.Warn("could not read runnable task work for admission", "issue", key, "error", readinessErr)
			} else {
				readyTaskWork = ready
			}
		}
		var ownsWait bool
		waitKnown := err == nil && a.taskWaitOwned != nil
		if waitKnown && len(snapshot.TaskWaits()) != 0 {
			var waitErr error
			ownsWait, waitErr = a.taskWaitOwned(ctx, snapshot)
			if waitErr != nil {
				waitKnown = false
				a.log.Warn("could not read task wait ownership for admission", "issue", key, "error", waitErr)
			}
		}
		positional, visible := snapshot.PositionalPlan(), snapshot.Admission.BlockedBy
		if !positional {
			snapshot.Admission.BlockedBy = nil
		}
		var entryPlan *dispatch.WorkflowPlan
		if err == nil && positional && snapshot.Open && dispatch.ActiveStatus(snapshot.Status) && snapshot.Plan.Generation > 0 &&
			snapshot.Plan.ID == workflow.PlanID(key, uint64(snapshot.Plan.Generation)) {
			entryPlan = snapshot.Plan
		}
		readings[key] = taskAdmissionRead{facts: snapshot.Admission, visibleBlockers: visible, revision: snapshot.Revision, status: snapshot.Status,
			parent: parent, boundParent: boundParent, readyTaskWork: readyTaskWork, positionalPlan: positional, entryPlan: entryPlan, err: err,
			ownsStandingWait: ownsWait, waitKnown: waitKnown, approved: err == nil && snapshot.Approval.Required && snapshot.Approval.Approved,
			open: snapshot.Open, canResumeInSlot: snapshot.Open && snapshot.Labeled && dispatch.ActiveStatus(snapshot.Status), rereadsAsked: rereadsAsked}
	}
	return context.WithValue(ctx, taskAdmissionReadKey{}, readings)
}

// ReadTaskBoundParent takes the parent binding from the workflow snapshot already read for admission.
func ReadTaskBoundParent(ctx context.Context, key string, seq int64) (string, error) {
	read, found := taskAdmissionReadOf(ctx, key)
	if read.err != nil {
		return "", read.err
	}
	if !found || read.revision < seq || !read.open {
		return "", fmt.Errorf("the workflow snapshot for %s does not cover its open revision %d", key, seq)
	}
	return read.boundParent, nil
}

func knownTaskAdmission(ctx context.Context, issue record.Issue) (taskAdmissionRead, bool) {
	read, found := taskAdmissionReadOf(ctx, issue.Key)
	return read, found && (read.err != nil || read.revision >= issue.LastDispatchSeq)
}

// UsesTypedAdmission keeps the local blocker copy only for a positively identified older wire.
func (a *Admission) UsesTypedAdmission(ctx context.Context, issue string) bool {
	if a.taskAdmission == nil {
		return false
	}
	read, known := taskAdmissionReadOf(ctx, issue)
	return !known || !read.fromOlderWire()
}

func (a *Admission) usesLegacyChildWaits(ctx context.Context, issue record.Issue) bool {
	if a.taskAdmission == nil {
		return true
	}
	read, known := knownTaskAdmission(ctx, issue)
	return known && read.fromOlderWire()
}

func (a *Admission) readTaskAfterCommit(ctx context.Context, issue string) {
	if a.taskReader != nil {
		pg.OnCommit(ctx, func() { a.taskReader(issue) })
	}
}

// ChildAdmissionBinding describes the parent of a child in the current Dispatch workflow read.
type ChildAdmissionBinding struct {
	Parent   string
	Revision int64
}

type childAdmissionBindingsKey struct{}

// WithChildAdmissionBindings carries the child bindings checked before the admission transaction.
func WithChildAdmissionBindings(ctx context.Context, bindings map[string]ChildAdmissionBinding) context.Context {
	return context.WithValue(ctx, childAdmissionBindingsKey{}, bindings)
}

func (a *Admission) UseExperiments(experiments []config.Experiment) {
	a.experiments = experiments
}

func (a *Admission) UseClock(clock func() time.Time) {
	a.now = clock
}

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

func New(store record.Store, engine *workflow.Engine, cap int, project string, log *slog.Logger) *Admission {
	if log == nil {
		log = slog.Default()
	}
	return &Admission{store: store, engine: engine, cap: cap, project: project, log: log, now: time.Now, barrier: intake.NoBarrier(),
		stalledTreeNotice: config.DefaultStalledTreeNotice,
		pending:           make(map[string]heldSummary), unclassifiedLogged: make(map[string]uint64),
		waitsLogged: make(map[string][]string), answeredReadAfter: afterFunc}
}

func (a *Admission) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	op := &operation{Admission: a, fact: startFact(fact, a.now())}
	ctx = context.WithValue(ctx, factReadsKey{}, new(int))
	switch read := fact.(type) {
	case intake.RankOrder:
		if read.Project != a.project {
			op.pendingRank = intake.ProjectUpdated{Project: read.Project, Seq: read.Seq, RankRevision: &read.Revision}
			break
		}
		matched, err := op.applyRankOrder(ctx, tx, read)
		if err != nil || !matched {
			return intake.Result{}, err
		}
		op.rankNeedsTaskRead = a.taskAdmission != nil
	case intake.ProjectUpdated:
		op.pendingRank = fact
		if read.AsksReread && read.Project == a.project {
			op.fact.owes = true
			a.askReread()
		}
	case intake.RankDecisionRead:
		if err := store.LockAdmission(ctx, tx); err != nil {
			return intake.Result{}, err
		}
		matched, err := op.applyRankRead(ctx, tx, read)
		if err != nil || !matched {
			return intake.Result{}, err
		}
	default:
		if reopenDecisionOf(ctx, fact) == nil {
			op.pendingRank = fact
		}
	}
	if op.rankNeedsTaskRead {
		op.fact.owes = true
		op.endFact(ctx)
		return intake.Result{}, nil
	}
	refusal, err := op.applyFact(ctx, tx, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if err := op.observePendingRank(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	block := op.last != nil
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
	if err := op.endPass(ctx, tx, tick, block); err != nil {
		return intake.Result{}, err
	}
	op.endFact(ctx)
	return intake.Result{Refusal: refusal}, nil
}

func (a *operation) endPass(ctx context.Context, tx pgx.Tx, tick, block bool) error {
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
	if tick {
		if err := a.logTickSlots(ctx, tx, final); err != nil {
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
	if _, err := a.store.QueueAdmissionBlock(ctx, tx, a.project, judged.admission(a.cap).Block); err != nil {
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

func (a *Admission) logTickSlots(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) error {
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
	return nil
}

func (a *Admission) OpenFact(ctx context.Context) context.Context {
	return context.WithValue(a.engine.OpenFact(ctx), factDebtKey{a}, &factDebt{})
}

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
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
	if paused, err := a.paused(ctx, tx); err != nil || paused {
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

func (a *Admission) paused(ctx context.Context, tx pgx.Tx) (bool, error) {
	p, found, err := store.OpenOrLastPauseTx(ctx, tx, a.project)
	if err != nil {
		return false, fmt.Errorf("read whether %s is paused: %w", a.project, err)
	}
	return found && !p.Ended(), nil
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
			a.addDebt(ctx, true, false)
			return nil
		}
	}
	return nil
}

func (a *operation) applyFact(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	if owed, ok := fact.(intake.OwedPass); ok {
		return nil, a.applyOwedPass(ctx, tx, owed)
	}
	if position, ok := fact.(intake.DispatchConsumerPosition); ok {
		return nil, a.release(ctx, tx, position)
	}
	if _, ok := fact.(intake.LingerDeadline); ok {
		return nil, nil
	}
	if _, ok := fact.(intake.ControllerTick); ok {
		_, _, err := a.promoteHolds(ctx, tx, true, signals.PassTick)
		return nil, err
	}
	if handover, ok := fact.(intake.Handover); ok {
		if err := a.consumeHandover(ctx, tx, handover); err != nil {
			return nil, err
		}
		return nil, a.promoteWritten(ctx, tx)
	}
	if changed, ok := fact.(intake.P0BoundChanged); ok {
		if err := store.LockAdmission(ctx, tx); err != nil {
			return nil, err
		}
		if err := a.recordP0BoundChange(ctx, tx, changed.Change); err != nil {
			return nil, err
		}
		_, _, err := a.promote(ctx, tx)
		return nil, err
	}
	if leave, ok := fact.(intake.TreeLeave); ok {
		return a.applyTreeLeave(ctx, tx, leave.Issue)
	}

	observation, ok := fact.(intake.DispatchIssue)
	if !ok {
		if _, deadline := fact.(intake.SignalDeadline); deadline {
			_, _, err := a.promoteHolds(ctx, tx, true, signals.PassDeadline)
			return nil, err
		}
		if passFact(fact) {
			_, _, err := a.promote(ctx, tx)
			return nil, err
		}
		if _, confirmed := fact.(intake.TaskConfirmed); confirmed {
			a.fact.owes = true
			return nil, nil
		}
		a.oweWritten(ctx)
		return nil, nil
	}
	if reopenDecisionOf(ctx, fact) != nil {
		return nil, a.issuePass(ctx, tx, true)
	}
	if err := a.applyReread(ctx, tx, observation.Reread); err != nil {
		return nil, err
	}

	stored, err := a.store.Issue(ctx, tx, observation.Key)
	if err != nil {
		return nil, fmt.Errorf("read admission issue %s: %w", observation.Key, err)
	}
	if observation, err = workflow.SettleRetainedRepository(observation, stored); err != nil {
		return nil, err
	}
	reparents := len(observation.Reread) > 0 || workflow.DispatchParentChangedInFact(ctx)
	if stored != nil {
		reparents = reparents || !stored.Outdates(record.EventSeq, observation.Seq) && !sameParent(stored.Parent, record.ParentOf(observation.Parent))
		if err := a.applyObservation(ctx, tx, *stored, observation); err != nil {
			return nil, err
		}
		return nil, a.issuePass(ctx, tx, reparents)
	}
	if observation.OutdatedBy != 0 {
		return nil, a.issuePass(ctx, tx, reparents)
	}
	if observation.LabelledTriageRoot() && observation.LabelSetByPerson() {
		if err := a.queuePersonHandover(ctx, tx, observation.Key, observation.Seq, "triage", "event"); err != nil {
			return nil, err
		}
	}
	if observation.Status != "todo" || !observation.HandedOver {
		if observation.Status == "todo" {
			a.log.Debug("admission: not handed to Legion", "issue", observation.Key, "label", dispatch.LegionLabel)
		}
		a.refreshHeldSummary(observation)
		return nil, a.issuePass(ctx, tx, reparents)
	}
	a.mu.Lock()
	hold, held := a.pending[observation.Key]
	a.mu.Unlock()
	if held && observation.Seq <= hold.summary.Seq {
		return nil, a.issuePass(ctx, tx, reparents)
	}
	if err := a.putNewRoot(ctx, tx, observation, true); err != nil {
		return nil, err
	}
	return nil, a.issuePass(ctx, tx, reparents || observation.Parent != "")
}

func (a *operation) applyTreeLeave(ctx context.Context, tx pgx.Tx, observation intake.DispatchIssue) (*intake.Refusal, error) {
	stored, err := a.store.Issue(ctx, tx, observation.Key)
	if err != nil {
		return nil, fmt.Errorf("read admission issue %s: %w", observation.Key, err)
	}
	if stored == nil {
		return nil, nil
	}
	if stored.Outdates(record.EventSeq, observation.Seq) {
		if deref(stored.Parent) != observation.Parent || !stored.HandedOver {
			return nil, nil
		}
		observation.Title, observation.Rank, observation.Status = stored.Title, stored.Rank, cmp.Or(stored.DispatchStatus, observation.Status)
	}
	if left, err := a.leaveOnEvidence(ctx, tx, *stored, observation); err != nil || !left {
		return nil, err
	}
	return nil, a.issuePass(ctx, tx, true)
}

func (a *operation) issuePass(ctx context.Context, tx pgx.Tx, reparents bool) error {
	if !reparents {
		a.oweWritten(ctx)
		return nil
	}
	return a.promoteWritten(ctx, tx)
}

func (a *operation) oweWritten(ctx context.Context) {
	if record.RecordsWritten(ctx) {
		a.fact.owes, a.fact.wrote = true, true
	} else if a.catchUpPassOwed() {
		a.fact.owes = true
	}
}

func (a *operation) promoteWritten(ctx context.Context, tx pgx.Tx) error {
	if !record.RecordsWritten(ctx) {
		a.oweWritten(ctx)
		return nil
	}
	_, _, err := a.promote(ctx, tx)
	return err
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
		intake.ProjectUpdated, intake.RankOrder, intake.RankDecisionRead, intake.RankExpired:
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

func (a *Admission) queuePersonHandover(ctx context.Context, tx pgx.Tx, key string, seq int64, observedStatus, source string) error {
	pending, err := a.store.PersonHandoverPending(ctx, tx, key)
	if err != nil || pending {
		return err
	}
	landed, err := a.ownTodoLanded(ctx, tx, key, seq, source)
	if err != nil || landed {
		return err
	}
	if err := a.enqueue(ctx, tx, key, record.PersonHandoverStatusWrite("todo", observedStatus), a.now()); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { a.log.Info("admission: queued a person's handover", "issue", key, "source", source) })
	return nil
}

type tickReading struct {
	held    []record.HeldIssue
	blocked []record.BlockedIssue
	slots   *record.SlotsReading
	unread  error
}

func (a *Admission) tickRead(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) (tickReading, error) {
	judged, err := final()
	if err != nil {
		return tickReading{}, err
	}
	block := judged.admission(a.cap).Block
	a.logUnclassified(block.Held, judged.issues)
	read := tickReading{held: block.Held, blocked: block.Blocked}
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
	reading, _ := blockers.SlotsReading(in)
	return reading, nil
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
	issue         record.Issue
	root          record.Issue
	role          claim.Role
	token         claim.Token
	run           record.Run
	step          record.RunningStep
	deliveryPhase phase.Phase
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
		deliveryPhase := step.Phase
		step.Role = run.Role
		if at, ok := run.Phase(); ok {
			step.Phase = at
		}
		workers = append(workers, phaseWorker{issue: issue, root: root, role: run.Role, token: token, run: run, step: step, deliveryPhase: deliveryPhase})
	}
	return workers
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

func (a *Admission) Reconcile(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target intake.RecoveryBarrier, position intake.DispatchConsumerPosition) ([]string, error) {
	return a.reconcile(ctx, tx, summaries, target, position, true)
}

func (a *Admission) Recover(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target intake.RecoveryBarrier, position intake.DispatchConsumerPosition) ([]string, error) {
	return a.reconcile(ctx, tx, summaries, target, position, false)
}

func (a *Admission) reconcile(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, target intake.RecoveryBarrier, position intake.DispatchConsumerPosition, boot bool) ([]string, error) {
	op := &operation{Admission: a}
	name := "admit.Recover"
	if boot {
		name = "admit.Reconcile"
	}
	op.fact = factRun{name: name, repairs: true, began: a.now()}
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

	var withoutAdmission map[string]int64
	if !boot {
		withoutAdmission, err = a.recoveryListingSequences(ctx, tx, summaries)
		if err != nil {
			return nil, err
		}
	}
	caughtUp := position.Reached(target)
	deferred := make(map[string]intake.DispatchIssue)
	var refused []string
	for _, summary := range parentsFirst(summaries) {
		var outcome summaryOutcome
		if applied, found := withoutAdmission[summary.Key]; found && !summaryNeedsApply(summary) {
			switch {
			case a.summaryOutdated(summary, applied):
				outcome = summaryStale
			case !caughtUp && summary.Seq > 0:
				outcome = summaryHeld
			}
		} else {
			outcome, err = a.applySummary(ctx, tx, summary, live, !caughtUp)
			if err != nil {
				return nil, err
			}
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

	if _, _, err := op.promote(ctx, tx); err != nil {
		return nil, err
	}
	if err := op.endPass(ctx, tx, false, true); err != nil {
		return nil, err
	}
	op.endFact(ctx)
	return refused, nil
}

// summaryNeedsApply answers whether applyListed would do anything for a listed summary that the
// record holds no issue row for. Recovery reads the applied sequence of every other summary in one
// query and decides it there, with no read of its own.
func summaryNeedsApply(summary intake.DispatchIssue) bool {
	return summaryCanAdmit(summary) || summaryCancelsUnderParent(summary)
}

func summaryCanAdmit(summary intake.DispatchIssue) bool {
	return summary.Status == "todo" && (summary.HandedOver || summary.Parent != "") ||
		summary.LabelledTriageRoot() && summary.LabelSetByPerson() || summary.LinksKnown
}

// summaryCancelsUnderParent names a closed child whose close cancelled it. applyListed passes it to
// the workflow engine even with no issue row of its own, and the engine wakes a parent whose last
// open child has closed, so recovery keeps it on the apply path.
func summaryCancelsUnderParent(summary intake.DispatchIssue) bool {
	return summary.Status == record.DoneStatus && summary.CancelledCloseSeq > 0 && summary.Parent != ""
}

func (a *Admission) recoveryListingSequences(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue) (map[string]int64, error) {
	return a.listingSequencesWithoutAdmission(ctx, tx, summaries, "recovery")
}

// heldListingSequences reads what the release of the held summaries would otherwise read one key at
// a time. A consumer that falls far behind can hold every unrecorded closed summary of a listing,
// and the release runs inside the transaction that holds the project's event-processing lock: at
// 350,000 held summaries the per-key reads of applySummary are 700,000 queries under that lock.
// These two queries take their place, and only a summary that can admit or wake a parent still
// goes through applySummary.
func (a *operation) heldListingSequences(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue) (map[string]int64, error) {
	return a.listingSequencesWithoutAdmission(ctx, tx, summaries, "the release of the held summaries")
}

// listingSequencesWithoutAdmission answers, for each listed summary that admits nothing and wakes
// nobody, how far the daemon has applied that issue's facts, and leaves out every summary the
// record holds an issue row for. Those rows are what applySummary would read key by key; a summary
// this map names needs no read of its own, since applyListed does nothing for it beyond the
// comparison with that sequence. It reads issues by key alone, as applySummary's own read does.
func (a *Admission) listingSequencesWithoutAdmission(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue, what string) (map[string]int64, error) {
	var inactive []string
	for _, summary := range summaries {
		if !summaryNeedsApply(summary) {
			inactive = append(inactive, summary.Key)
		}
	}
	if len(inactive) == 0 {
		return nil, nil
	}
	stored, err := a.store.IssuesByKey(ctx, tx, inactive)
	if err != nil {
		return nil, fmt.Errorf("read %s's recorded issues: %w", what, err)
	}
	applied, err := a.store.DispatchIssuesApplied(ctx, tx, inactive)
	if err != nil {
		return nil, fmt.Errorf("read %s's applied Dispatch sequences: %w", what, err)
	}
	for _, issue := range stored {
		delete(applied, issue.Key)
	}
	return applied, nil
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
		PrioritySeq:     observation.Seq,
		HandedOver:      observation.HandedOver,
		LastDispatchSeq: observation.Seq,
		DispatchStatus:  observation.Status,
		TodoMoveSeq:     observation.TodoMove(),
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
	if stored != nil && !listedAncestorReopen(*stored, summary) && !boundAncestorReopen(stored, summary) &&
		a.engine.LeavesTaskRootStatus(*stored, summary) {
		return summaryAwaitingReopen, nil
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
	if store.InAdmission(ctx) && NeedsRetainedListing(stored, summary) {
		return summaryApplied, fmt.Errorf("the admission listing of %s now needs retained tree settlement", summary.Key)
	}
	outcome := summaryApplied
	if hold && len(summary.ReopenedAncestors) != 0 {
		return summaryHeld, nil
	}
	if hold && (stored == nil && summary.Seq > 0 || stored != nil && stored.Behind(summary.Seq)) {
		if stored == nil || !summary.LinksKnown || !summaryLevel(*stored, summary) {
			return summaryHeld, nil
		}
		outcome = summaryHeld
	}
	decision, err := a.planReopenedIssue(ctx, tx, stored, summary, nil)
	if err != nil {
		return summaryApplied, err
	}
	if decision.Deferred {
		return summaryAwaitingReopen, nil
	}
	if decision.Join != nil {
		if err := a.engine.EnterBoundReopen(ctx, tx, *decision.Join, summary); err != nil {
			return summaryApplied, err
		}
	} else if err := a.applyListed(ctx, tx, summary, stored, live); err != nil {
		return summaryApplied, err
	}
	if summary.LinksKnown {
		if err := a.engine.TakeRead(ctx, tx, summary); err != nil {
			return summaryApplied, fmt.Errorf("take the links of the read of %s: %w", summary.Key, err)
		}
	}
	return outcome, nil
}

func listedAncestorReopen(stored record.Issue, summary intake.DispatchIssue) bool {
	return summary.HasAncestorReopen() && summary.HandedOver && stored.Readmittable() &&
		stored.StoppedBy == "" && !dispatch.Parked(stored.Status) && stored.Behind(summary.AncestorReopenSeq) &&
		sameParent(stored.Parent, record.ParentOf(summary.Parent)) &&
		(summary.Parent == "" || summary.TaskBoundKnown && !summary.TaskBound)
}

// listedMemberReopen is a closed member of a tree, under the parent it had, that Dispatch's parent-status
// rule reopened to an active status with an issue below it (INFRA-3570 R41).
func listedMemberReopen(stored record.Issue, summary intake.DispatchIssue) bool {
	return summary.AncestorReopened() && stored.Parent != nil && *stored.Parent == summary.Parent &&
		!claim.IsTreeRoot(stored.Key, stored.Tree) && stored.Phase == phase.Done && stored.StoppedBy == "" &&
		stored.Behind(summary.AncestorReopenSeq)
}

const reopenedMemberWaitLine = "admission: a member Dispatch's parent-status rule reopened waits for the re-admission of its tree's root; a later read of the member re-enters it"

func NeedsRetainedListing(stored *record.Issue, summary intake.DispatchIssue) bool {
	if stored == nil {
		return len(summary.ReopenedAncestors) != 0 || boundAncestorReopen(nil, summary) ||
			summary.TaskBoundKnown && summary.TaskBound && summary.Status == "todo"
	}
	if stored.Outdates(record.ReadSeq, summary.Seq) {
		return false
	}
	return len(summary.ReopenedAncestors) != 0 || boundAncestorReopen(stored, summary) ||
		summary.TaskBoundKnown && summary.TaskBound && stored.Behind(summary.Seq) ||
		stored.Status != summary.Status || stored.RepoChange != nil ||
		summary.HandedOver && stored.Readmittable() || summary.RepositoryRead != nil || summary.RepositoryRefusal != "" ||
		listingMovesTodoChild(*stored, summary)
}

func listingMovesTodoChild(stored record.Issue, summary intake.DispatchIssue) bool {
	if summary.Status != "todo" || stored.StoppedBy != "" || claim.IsTreeRoot(stored.Key, stored.Tree) {
		return false
	}
	if _, proven := workflow.ReadmissionOf(stored, summary); !proven {
		return false
	}
	return stored.StrandedTodo() && stored.TodoMoveSeq == 0 || summary.HandedOver && !(stored.Status == "todo" && stored.HandedOver)
}

func (a *Admission) reconcileRetainedListings(ctx context.Context, tx pgx.Tx, listings map[string]heldSummary) ([]rankInput, map[string]error, error) {
	if len(listings) == 0 {
		return nil, nil, nil
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	live := record.LiveRoots(read.issues, read.facts)
	summaries := make([]intake.DispatchIssue, 0, len(listings))
	for _, listing := range listings {
		summaries = append(summaries, listing.summary)
	}
	slices.SortFunc(summaries, func(left, right intake.DispatchIssue) int { return cmp.Compare(left.Key, right.Key) })
	inputs := make([]rankInput, 0, len(summaries))
	failed := map[string]error{}
	for _, summary := range parentsFirst(summaries) {
		var outcome summaryOutcome
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			ctx, settle := intake.OpenSettlers(ctx, a)
			var err error
			if outcome, err = a.applySummary(ctx, tx, summary, live, false); err != nil {
				return err
			}
			return settle(ctx, tx)
		}); err != nil {
			var changed *treelock.IssueChangedError
			if ctx.Err() != nil || errors.As(err, &changed) {
				return nil, nil, err
			}
			failed[summary.Key] = err
			continue
		}
		if outcome != summaryAwaitingReopen {
			inputs = append(inputs, issueRankInput(summary.Key, summary.Seq, summary.RankRevision, summary.Status, summary.Blockers))
		}
	}
	return inputs, failed, nil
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
	summaryAwaitingReopen
)

// NeedsReopenedAncestors applies the same child guard before reading Dispatch and under the admission lock.
func NeedsReopenedAncestors(child intake.DispatchIssue, stored *record.Issue) bool {
	return child.Status == "todo" && child.UnderParentOfItsProject() && (stored == nil || stored.Behind(child.Seq))
}

func boundAncestorReopen(stored *record.Issue, fact intake.DispatchIssue) bool {
	return fact.HasAncestorReopen() && fact.HandedOver && fact.UnderParentOfItsProject() && fact.TaskBoundKnown && fact.TaskBound &&
		(stored == nil || stored.Readmittable() && stored.StoppedBy == "" && stored.Behind(fact.AncestorReopenSeq))
}

// UseBoundReopenRetry arranges a fresh Dispatch read for a placement that cannot complete yet.
func (a *Admission) UseBoundReopenRetry(retry func(string, time.Time)) {
	a.boundReopenRetry = retry
}

func (a *Admission) waitForBoundReopen(ctx context.Context, issue, reason string, retryAt time.Time, retry bool) {
	a.logOnCommit(ctx, "admission: a bound issue waits to join its parent's tree", "issue", issue, "reason", reason)
	if retry && a.boundReopenRetry != nil {
		afterCommit(ctx, func() { a.boundReopenRetry(issue, retryAt) })
	} else if retry && a.taskAdmissionOwed != nil {
		afterCommit(ctx, func() { a.taskAdmissionOwed(issue) })
	}
}

// PlanReopenedIssue takes the ancestor proofs and decides whether custody can proceed for the child.
func (a *Admission) PlanReopenedIssue(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue,
	clearsStop func(record.Issue) bool,
) (ReopenDecision, error) {
	stored, err := a.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return ReopenDecision{}, err
	}
	return a.planReopenedIssue(ctx, tx, stored, fact, clearsStop)
}

func (a *Admission) planReopenedIssue(ctx context.Context, tx pgx.Tx, stored *record.Issue, fact intake.DispatchIssue,
	clearsStop func(record.Issue) bool,
) (ReopenDecision, error) {
	decision := ReopenDecision{Issue: fact.Key}
	if stored != nil && stored.Outdates(record.ReadSeq, fact.Seq) {
		return decision, nil
	}
	waiting, err := a.applyReopenedAncestors(ctx, tx, stored, fact)
	if err != nil {
		return decision, err
	}
	if waiting {
		decision.Deferred = true
		a.waitForBoundReopen(ctx, fact.Key, "an ancestor still needs admission", time.Time{}, true)
		return decision, nil
	}
	if len(fact.ReopenedAncestors) != 0 {
		stored, err = a.store.Issue(ctx, tx, fact.Key)
		if err != nil {
			return decision, err
		}
	}
	join, err := a.engine.PlanBoundReopen(ctx, tx, stored, fact)
	if err != nil || join == nil {
		return decision, err
	}
	if stored != nil && stored.StoppedBy != "" && (clearsStop == nil || !clearsStop(*stored)) {
		decision.Deferred = true
		retry := clearsStop == nil && (stored.StopSeq == 0 || stored.TodoClearsHold(fact.TodoMove()))
		a.waitForBoundReopen(ctx, fact.Key, "this fact does not clear its stop", time.Time{}, retry)
		return decision, nil
	}
	if join.Waiting != "" {
		decision.Deferred = true
		a.waitForBoundReopen(ctx, fact.Key, join.Waiting, join.RetryAt, true)
		return decision, nil
	}
	decision.Join = join
	return decision, nil
}

// EnterReopenedIssue applies a placement validated by PlanReopenedIssue in this transaction.
func (a *Admission) EnterReopenedIssue(ctx context.Context, tx pgx.Tx, decision ReopenDecision, fact intake.DispatchIssue) error {
	return a.engine.EnterBoundReopen(ctx, tx, *decision.Join, fact)
}

// ApplyReopenedAncestors takes the ancestor facts the child's read returned, root first, under the
// admission lock. Both a listing and the child's event use the ordinary listing rules.
func (a *Admission) ApplyReopenedAncestors(ctx context.Context, tx pgx.Tx, child intake.DispatchIssue) error {
	if len(child.ReopenedAncestors) == 0 {
		return nil
	}
	stored, err := a.store.Issue(ctx, tx, child.Key)
	if err != nil {
		return err
	}
	_, err = a.applyReopenedAncestors(ctx, tx, stored, child)
	return err
}

func (a *Admission) applyReopenedAncestors(ctx context.Context, tx pgx.Tx, stored *record.Issue, child intake.DispatchIssue) (bool, error) {
	if !NeedsReopenedAncestors(child, stored) {
		return false, nil
	}
	for _, fact := range child.ReopenedAncestors {
		ancestor, err := a.store.Issue(ctx, tx, fact.Key)
		if err != nil {
			return false, err
		}
		bound := boundAncestorReopen(ancestor, fact)
		if !bound && (ancestor == nil || ancestor.Project != a.project ||
			!listedAncestorReopen(*ancestor, fact) && !listedMemberReopen(*ancestor, fact)) {
			continue
		}
		outcome, err := a.applySummary(ctx, tx, fact, nil, false)
		if err != nil {
			return false, err
		}
		if bound && outcome == summaryAwaitingReopen {
			return true, nil
		}
	}
	return false, nil
}

func (a *Admission) applyListed(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue, stored *record.Issue, live map[string]struct{}) error {
	if stored != nil && stored.Outdates(record.ReadSeq, summary.Seq) {
		return nil
	}
	handed := summary.HandedOver
	if stored == nil {
		if summary.LabelledTriageRoot() && summary.LabelSetByPerson() {
			return a.queuePersonHandover(ctx, tx, summary.Key, summary.Seq, "triage", "listing")
		}
		if summaryCancelsUnderParent(summary) {
			_, err := a.engine.Apply(ctx, tx, summary)
			return err
		}
		if summary.Status != "todo" {
			return nil
		}
		recorded, err := a.engine.RecordChildAdmission(ctx, tx, summary)
		if err != nil {
			return fmt.Errorf("record %s under its parent's tree: %w", summary.Key, err)
		}
		if recorded {
			return nil
		}
		if !handed {
			a.log.Debug("admission: not handed to Legion", "issue", summary.Key, "label", dispatch.LegionLabel)
			return nil
		}
		return a.putNewRoot(ctx, tx, summary, false)
	}
	if err := a.engine.ApplyRepositoryChange(ctx, tx, *stored, summary); err != nil {
		return err
	}
	if NativeOrdinaryRootAdmission(*stored, summary) {
		readmitted, proven := summary.ReadmissionSeq()
		if !proven {
			a.logUnprovenReadmission(ctx, *stored, summary)
			return nil
		}
		return a.readmit(ctx, tx, *stored, observed{
			Title: summary.Title, Parent: summary.Parent, Rank: summary.Rank, Priority: summary.Priority, Resolved: summary.Resolved, PrioritySeq: summary.Seq,
			Status: "todo", Shown: summary.Status, Ancestry: summary.Ancestry, HandedOver: handed, Seq: summary.Seq, ReadmittedSeq: readmitted, TodoMove: readmitted,
		}, false)
	}
	if listedAncestorReopen(*stored, summary) {
		reopened := *stored
		reopened.ClosedOnChecksAt = nil
		return a.readmit(ctx, tx, reopened, observed{
			Title: summary.Title, Parent: summary.Parent, Rank: summary.Rank, Priority: summary.Priority, Resolved: summary.Resolved, PrioritySeq: summary.Seq,
			Status: summary.Status, Shown: summary.Status, Ancestry: summary.Ancestry, HandedOver: handed, Seq: summary.Seq,
			ReadmittedSeq: summary.AncestorReopenSeq, ActiveReopen: true,
		}, false)
	}
	if listedMemberReopen(*stored, summary) {
		reentered, err := a.engine.ReenterReopenedChild(ctx, tx, *stored, summary)
		if err != nil || reentered {
			return err
		}
		a.logOnCommit(ctx, reopenedMemberWaitLine, "issue", stored.Key, "tree", stored.Tree, "reopened", summary.AncestorReopenSeq)
		return nil
	}
	summary, err := a.heldAtListedTodo(ctx, tx, *stored, summary)
	if err != nil {
		return err
	}
	seq := max(stored.LastDispatchSeq, summary.Seq)
	readmitted, proven := summary.ReadmissionSeq()
	status := stored.Status
	moves := summary.Status != stored.Status || summary.Status == record.DoneStatus &&
		(summary.CancelledCloseSeq > 0 || summary.FoldedCloseSeq > 0) || workflow.ParkNotTaken(*stored, summary)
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
		if summary.Status == "todo" && !proven && !claim.IsTreeRoot(refreshed.Key, refreshed.Tree) {
			a.logUnprovenReadmission(ctx, *refreshed, summary)
			return nil
		}
		stored, status = refreshed, summary.Status
	}
	o := observed{
		Title: summary.Title, Parent: summary.Parent, Rank: summary.Rank, Priority: summary.Priority, Resolved: summary.Resolved, PrioritySeq: summary.Seq,
		Status: status, Shown: summary.Status, Ancestry: summary.Ancestry, HandedOver: handed, Seq: seq, ReadmittedSeq: readmitted, TodoMove: summary.TodoMove(),
	}
	if summary.Status == "todo" && handed && stored.Readmittable() && !stored.Outdates(record.EventSeq, summary.Seq) {
		if proven {
			return a.readmit(ctx, tx, *stored, o, false)
		}
		a.logUnprovenReadmission(ctx, *stored, summary)
		return nil
	}
	if stored.StoppedBy != "" && !record.OutOfWorkflow(summary.Status) {
		o.Status, o.HandedOver, o.Seq = stored.Status, stored.HandedOver, stored.LastDispatchSeq
		return a.recordObservation(ctx, tx, *stored, o)
	}
	decision, err := a.orphan(ctx, tx, *stored, summary.Status, handed, false)
	if err != nil {
		return err
	}
	if decision == isOrphan {
		move, proven := workflow.ReadmissionOf(*stored, summary)
		if !proven {
			a.logUnprovenReadmission(ctx, *stored, summary)
			return nil
		}
		o.ReadmittedSeq, o.TodoMove = max(move, summary.FirstLabelSeq), move
		pg.OnCommit(ctx, func() {
			a.log.Info("admission orphan", "issue", stored.Key, "parent", summary.Parent, "via", "listing")
		})
		return a.readmitOrphan(ctx, tx, *stored, o)
	}
	if summary.Status == "todo" && stored.Status == "in_progress" {
		if _, running := live[stored.Tree]; running {
			if stored.Behind(summary.Seq) {
				o.Status = stored.Status
				return a.recordObservation(ctx, tx, *stored, o)
			}
			if !stored.ShowPriority(o.Priority, o.Resolved, o.PrioritySeq) {
				return nil
			}
			if err := a.engine.WriteIssue(ctx, tx, *stored); err != nil {
				return fmt.Errorf("record the priorities the listing shows of %s: %w", stored.Key, err)
			}
			return nil
		}
	}
	if err := a.stampMovePastQueuedClose(ctx, tx, stored, summary); err != nil {
		return err
	}
	reenters := summary.Status == "todo" && summary.TodoMove() > 0 && stored.StrandedTodo() && stored.TodoMoveSeq == 0
	if err := a.recordObservation(ctx, tx, *stored, o); err != nil || !reenters {
		return err
	}
	refreshed, err := a.store.Issue(ctx, tx, stored.Key)
	if err != nil || refreshed == nil {
		return err
	}
	return a.engine.ReenterChild(ctx, tx, *refreshed, workflow.RecordedFact(*refreshed))
}

func (a *Admission) heldAtListedTodo(ctx context.Context, tx pgx.Tx, stored record.Issue, summary intake.DispatchIssue) (intake.DispatchIssue, error) {
	if stored.StoppedBy == "" || summary.Status != "todo" || !stored.Behind(summary.Seq) {
		return summary, nil
	}
	if stored.DispatchStatus == "todo" {
		applied, err := a.store.DispatchIssueApplied(ctx, tx, stored.Key)
		if err != nil {
			return summary, fmt.Errorf("read how far the daemon has applied the issue facts of %s: %w", stored.Key, err)
		}
		if applied < stored.LastDispatchSeq {
			summary.Seq = stored.LastDispatchSeq
			return summary, nil
		}
	}
	if move := summary.StatusMoveSeq; move > stored.LastDispatchSeq && move < summary.Seq {
		summary.Seq = move
	}
	return summary, nil
}

// stampMovePastQueuedClose records on the child's stored wait a move that is not the daemon's and
// reaches it past the close it asked Dispatch for. record.ChildOpen reads that stamp, so the
// parent waits for the child again.
//
// The queued close request is the key, not ClosedOnChecksAt: a child whose request still waits in
// the outbox has asked for a close Dispatch has not given, and that is the whole interval in which
// a person's move takes it back into its work. A child with no queued request is one Dispatch has
// already closed, or one that never asked, and neither is taken back by a listing.
//
// An actor is the whole proof of the writer. The daemon's own echo of the status the child ended
// in carries DaemonActor, and a listing whose event window holds no status change carries no actor
// at all; neither stamps. A stale listing never reaches here, since applyListed returns above for
// a sequence the record outdates, and the stamp only ever rises.
func (a *Admission) stampMovePastQueuedClose(ctx context.Context, tx pgx.Tx, stored *record.Issue, summary intake.DispatchIssue) error {
	if summary.DaemonActor || summary.DispatchUser() == "" || record.OutOfWorkflow(summary.Status) ||
		!record.ClosedByItsRecord(*stored) || !stored.Behind(summary.Seq) {
		return nil
	}
	queued, err := a.store.CloseRequestQueued(ctx, tx, stored.Key, stored.Generation)
	if err != nil {
		return err
	}
	if !queued {
		return nil
	}
	var wait record.StoredWait
	if len(stored.CloseWait) > 0 {
		if err := json.Unmarshal(stored.CloseWait, &wait); err != nil {
			return fmt.Errorf("read the stored wait of %s for the move past its queued close: %w", stored.Key, err)
		}
	}
	if wait.ClosedAtSeq == 0 {
		wait.ClosedAtSeq = stored.LastDispatchSeq
	}
	if summary.Seq <= wait.PersonMovedAtSeq {
		return nil
	}
	wait.PersonMovedAtSeq = summary.Seq
	encoded, err := json.Marshal(wait)
	if err != nil {
		return fmt.Errorf("record the move of %s past its queued close: %w", stored.Key, err)
	}
	stored.CloseWait = encoded
	a.log.Info("admission: a move that is not the daemon's reached an issue past the close it asked Dispatch for; its parent waits for it again",
		"issue", stored.Key, "status", summary.Status, "sequence", summary.Seq, "closedAtSeq", wait.ClosedAtSeq)
	return nil
}

func (a *Admission) logUnprovenReadmission(ctx context.Context, stored record.Issue, summary intake.DispatchIssue) {
	a.logOnCommit(ctx, "admission: a listing re-admits no issue whose Dispatch event log proves no move back to todo; it waits for the issue's next event or the next reconcile",
		"issue", stored.Key, "listed", summary.Seq, "recorded", stored.LastDispatchSeq)
}

func (a *Admission) unrecordedSummaryStale(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue) (bool, error) {
	applied, err := a.store.DispatchIssueApplied(ctx, tx, summary.Key)
	if err != nil {
		return false, fmt.Errorf("read how far the daemon has applied the issue facts of %s: %w", summary.Key, err)
	}
	return a.summaryOutdated(summary, applied), nil
}

func (a *Admission) ownTodoLanded(ctx context.Context, tx pgx.Tx, key string, seq int64, source string) (bool, error) {
	covered, err := record.OwnWriteLanded(ctx, a.store, tx, key, "todo", seq)
	if err != nil {
		return false, fmt.Errorf("read the daemon's own status writes of %s: %w", key, err)
	}
	if !covered {
		return false, nil
	}
	a.log.Debug("admission: the daemon's own todo write of the issue read it at or after this reading; it queues no handover",
		"issue", key, "source", source, "seq", seq)
	return true, nil
}

func (a *Admission) summaryOutdated(summary intake.DispatchIssue, applied int64) bool {
	if !record.Outdated(record.ReadSeq, applied, summary.Seq) {
		return false
	}
	a.log.Debug("admission: the listing is older than an issue fact of the issue the daemon applied; it records nothing",
		"issue", summary.Key, "listed", summary.Seq, "applied", applied)
	return true
}

// applyObservation applies one Dispatch event of a recorded issue. An event the record already
// passed applies only as the listed resume of a stopped issue (workflow.DispatchResumeAtListedSeq).
// Where that todo is older than the record, a listing recorded the root after it: the root runs again
// on the todo's move, and keeps the newer title, parent, ancestry, rank, priority, resolution and
// sequence the listing recorded. Where the record shows a close since that todo, the root stays closed
// without the stop.
func (a *Admission) applyObservation(ctx context.Context, tx pgx.Tx, stored record.Issue, observation intake.DispatchIssue) error {
	older := observation.Seq > 0 && observation.Seq < stored.LastDispatchSeq
	listed := workflow.DispatchResumeAtListedSeq(ctx, stored.Key, observation.Seq)
	passed := stored.Outdates(record.EventSeq, observation.Seq) && (older || !listed)
	cleared := workflow.StopCleared(ctx, stored.Key) && claim.IsTreeRoot(stored.Key, stored.Tree)
	if passed && !cleared && !listed {
		if !workflow.DispatchEventFirstInFact(ctx, stored.Key, observation.Seq) {
			return nil
		}
		_, err := a.leaveOnEvidence(ctx, tx, stored, observation)
		return err
	}
	if a.engine.TaskRootStatusWaitsForHistory(stored, observation) {
		return nil
	}
	handed := observation.HandedOver
	readmitted, proven := workflow.ReadmissionOf(stored, observation)
	o := observed{
		Title: observation.Title, Parent: observation.Parent, Rank: observation.Rank, Priority: observation.Priority, Resolved: observation.Resolved, PrioritySeq: observation.Seq,
		Status: observation.Status, Shown: observation.Status, Ancestry: observation.Ancestry, HandedOver: handed, Seq: observation.Seq, ReadmittedSeq: readmitted, TodoMove: observation.TodoMove(),
	}
	if passed {
		status := observation.Status
		if stored.Status == record.DoneStatus {
			status = stored.Status
		}
		o = observed{
			Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved,
			Status: status, Shown: stored.DispatchStatus, Ancestry: stored.Ancestry, HandedOver: stored.HandedOver, Seq: observation.Seq,
			ReadmittedSeq: readmitted, TodoMove: observation.TodoMove(),
		}
		if !cleared {
			o.Shown, o.Seq = observation.Status, stored.LastDispatchSeq
		}
	}
	if stored.StoppedBy != "" && !record.OutOfWorkflow(observation.Status) {
		o.Status = stored.Status
		return a.recordObservation(ctx, tx, stored, o)
	}
	if passed && cleared && stored.Status == record.DoneStatus && stored.DispatchStatus == record.DoneStatus {
		o.Seq = stored.LastDispatchSeq
		return a.recordObservation(ctx, tx, stored, o)
	}
	needsReopen := a.engine.NeedsTaskRootReopen(stored, observation)
	if needsReopen && (observation.Status != "todo" || !handed || !intake.TaskRootReopened(ctx, observation.Key, observation.Seq)) {
		return nil
	}
	if needsReopen || observation.TaskBound && handed && observation.Status == "todo" && stored.VerifiedClosedRoot() {
		if !proven {
			return a.leaveUnproven(ctx, stored, observation)
		}
		o.TodoMove = readmitted
		request := workflow.RequestOf(observation)
		request.Recorded = stored.Status == "todo"
		return a.continueChange(ctx, tx, stored, o, request)
	}
	if NativeOrdinaryRootAdmission(stored, observation) {
		if !proven {
			return a.leaveUnproven(ctx, stored, observation)
		}
		return a.readmit(ctx, tx, stored, o, false)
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
				if !proven {
					return a.leaveUnproven(ctx, stored, observation)
				}
				pg.OnCommit(ctx, func() {
					a.log.Info("admission hand-over", "issue", stored.Key, "tree", handover.Tree, "linger", handover.Generation)
				})
				return a.readmitHanded(ctx, tx, stored, o)
			}
		}
	}
	if observation.Status == "todo" && handed && stored.Readmittable() {
		if !proven {
			return a.leaveUnproven(ctx, stored, observation)
		}
		return a.readmit(ctx, tx, stored, o, false)
	}
	decision, err := a.orphan(ctx, tx, stored, observation.Status, handed, workflow.TodoMoveClearsStop(stored, observation))
	if err != nil {
		return err
	}
	if decision == isOrphan && !proven {
		return a.leaveUnproven(ctx, stored, observation)
	}
	if decision == isOrphan {
		pg.OnCommit(ctx, func() { a.log.Info("admission orphan", "issue", stored.Key, "parent", observation.Parent) })
		return a.readmitOrphan(ctx, tx, stored, o)
	}
	if left, err := a.leaveOnEvidence(ctx, tx, stored, observation); err != nil || left {
		return err
	}
	return a.recordObservation(ctx, tx, stored, o)
}

func (a *Admission) leaveOnEvidence(ctx context.Context, tx pgx.Tx, stored record.Issue, observation intake.DispatchIssue) (bool, error) {
	if stored.StoppedBy != "" {
		return false, nil
	}
	leaves, err := a.leavesItsTree(ctx, tx, stored, observation)
	if err != nil || !leaves {
		return false, err
	}
	return true, a.readmitLeaver(ctx, tx, stored, observation)
}

func (a *Admission) leavesItsTree(ctx context.Context, tx pgx.Tx, stored record.Issue, observation intake.DispatchIssue) (bool, error) {
	if !observation.HandedOver || observation.Status == "" || record.OutOfWorkflow(observation.Status) || stored.Phase == "" || stored.Phase == phase.Done ||
		!observation.AncestorsKnown || observation.Parent == "" && !observation.ParentKnown {
		return false, nil
	}
	return a.engine.LeftTree(ctx, tx, stored, observation.Parent, observation.Ancestors)
}

func (a *Admission) readmitLeaver(ctx context.Context, tx pgx.Tx, stored record.Issue, observation intake.DispatchIssue) error {
	left := stored.Tree
	pg.OnCommit(ctx, func() {
		a.log.Info("admission: a member whose Dispatch parent is outside its tree leaves that tree and runs as a tree of its own",
			"issue", stored.Key, "tree", left, "parent", observation.Parent, "status", observation.Status)
	})
	o := observed{
		Title: observation.Title, Parent: observation.Parent, Rank: observation.Rank, Priority: observation.Priority, Resolved: observation.Resolved,
		Status: observation.Status, Shown: observation.Status, Ancestry: observation.Ancestry, HandedOver: observation.HandedOver, Seq: max(stored.LastDispatchSeq, observation.Seq),
		ReadmittedSeq: observation.Seq, TodoMove: observation.TodoMove(), OnlyLeavesTree: true,
	}
	if err := a.readmitHanded(ctx, tx, stored, o); err != nil {
		return err
	}
	moved, err := a.store.Issue(ctx, tx, stored.Key)
	if err != nil {
		return err
	}
	if moved == nil {
		return fmt.Errorf("tell the tree of %s that %s left it: its new generation is not recorded", left, stored.Key)
	}
	return a.engine.TellLeftTree(ctx, tx, moved, observation, left)
}

const unprovenObservationLine = "admission: an event re-admits no issue whose move back to todo nothing proves; the issue reconcile reads its Dispatch event log for that move"

func (a *Admission) leaveUnproven(ctx context.Context, stored record.Issue, observation intake.DispatchIssue) error {
	a.logOnCommit(ctx, unprovenObservationLine, "issue", stored.Key, "seq", observation.Seq, "recorded", stored.LastDispatchSeq)
	a.engine.RereadOnCommit(ctx, stored.Key)
	return nil
}

// NativeOrdinaryRootAdmission is the eligibility of a native ordinary root's re-admission on a
// todo: a verifying root, not at its verified close, whose history read (TaskRootHistory) covers
// exactly the record up to the todo. The listing's proof of the move back to todo
// (daemon listingReadmits) reads the same predicate.
func NativeOrdinaryRootAdmission(stored record.Issue, observation intake.DispatchIssue) bool {
	history := observation.TaskRootHistory
	return stored.Phase == phase.Verifying && !stored.VerifiedClosedRoot() &&
		claim.IsTreeRoot(stored.Key, stored.Tree) && observation.HandedOver && observation.Status == "todo" &&
		history != nil && history.After == stored.LastDispatchSeq && history.Through == observation.Seq &&
		stored.Behind(observation.Seq)
}

func (a *Admission) consumeHandover(ctx context.Context, tx pgx.Tx, fact intake.Handover) error {
	stored, err := a.store.Issue(ctx, tx, fact.Issue)
	if err != nil || stored == nil || stored.StoppedBy != "" {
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
	move := fact.TodoMoveSeq
	if move <= 0 && stored.DispatchStatus == "todo" {
		move = stored.TodoMoveSeq
	}
	if move <= 0 {
		a.logOnCommit(ctx, "admission hand-over left unproven: the record proves no move back to todo; the issue reconcile reads its Dispatch event log",
			"issue", fact.Issue, "tree", fact.Tree, "recorded", stored.LastDispatchSeq)
		a.engine.RereadOnCommit(ctx, fact.Issue)
		return nil
	}
	pg.OnCommit(ctx, func() {
		a.log.Info("admission hand-over", "issue", fact.Issue, "tree", fact.Tree, "linger", fact.Generation, "via", "outbox")
	})
	o := observed{
		Title: stored.Title, Parent: deref(stored.Parent), Rank: stored.Rank, Priority: stored.Priority, Resolved: stored.Resolved, PrioritySeq: stored.PrioritySeq, Ancestry: stored.Ancestry, Seq: stored.LastDispatchSeq,
		ReadmittedSeq: move, TodoMove: move,
	}
	return a.readmitHanded(ctx, tx, *stored, o)
}

type orphanDecision uint8

const (
	notOrphan orphanDecision = iota
	isOrphan
)

// orphan is a handed-over child's todo under a tree that is not live (a lingering or ended root): it
// re-admits the child as its own tree. A child whose record already reads todo re-admits so only on
// its own authorized move back to todo (ownMove), such as the one that clears its hold.
func (a *Admission) orphan(ctx context.Context, tx pgx.Tx, stored record.Issue, status string, handed, ownMove bool) (orphanDecision, error) {
	if status != "todo" || !handed || claim.IsTreeRoot(stored.Key, stored.Tree) || (stored.Status == "todo" && stored.HandedOver && !ownMove) {
		return notOrphan, nil
	}
	root, err := a.store.Issue(ctx, tx, stored.Tree)
	if err != nil {
		return notOrphan, fmt.Errorf("read the tree root of %s: %w", stored.Key, err)
	}
	if root == nil {
		return isOrphan, nil
	}
	live, err := record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps())
	if err != nil {
		return notOrphan, fmt.Errorf("read whether %s's tree is live: %w", stored.Key, err)
	}
	if live {
		return notOrphan, nil
	}
	return isOrphan, nil
}

type observed struct {
	Title, Parent, Rank, Status, Shown string
	Priority                           record.Priority
	Resolved                           record.Resolved
	PrioritySeq                        int64
	Ancestry                           []string
	HandedOver                         bool
	Seq                                int64
	ReadmittedSeq                      int64
	TodoMove                           int64
	ActiveReopen                       bool
	OnlyLeavesTree                     bool
}

func (a *Admission) recordObservation(ctx context.Context, tx pgx.Tx, stored record.Issue, o observed) error {
	ancestry, err := a.engine.Ancestry(ctx, tx, stored, o.Ancestry)
	if err != nil {
		return fmt.Errorf("read whether %s ran as a tree of its own: %w", stored.Key, err)
	}
	shown := stored
	if !shown.ShowPriority(o.Priority, o.Resolved, o.PrioritySeq) && stored.Title == o.Title && stored.Rank == o.Rank && stored.Status == o.Status && stored.DispatchStatus == o.Shown &&
		stored.HandedOver == o.HandedOver && sameParent(stored.Parent, record.ParentOf(o.Parent)) && stored.LastDispatchSeq == o.Seq &&
		stored.TodoMoveSeq >= o.TodoMove && slices.Equal(stored.Ancestry, ancestry) {
		return nil
	}
	if store.InAdmission(ctx) {
		stands, err := a.lockListedIssue(ctx, tx, stored)
		if err != nil {
			return err
		}
		if !stands {
			if owe := a.taskAdmissionOwed; owe != nil {
				pg.OnCommit(ctx, func() { owe(stored.Key) })
			}
			return nil
		}
	}
	stored.Title = o.Title
	stored.Parent = record.ParentOf(o.Parent)
	stored.Rank = o.Rank
	stored.ShowPriority(o.Priority, o.Resolved, o.PrioritySeq)
	stored.Status = o.Status
	stored.DispatchStatus = o.Shown
	stored.TodoMoveSeq = max(stored.TodoMoveSeq, o.TodoMove)
	stored.HandedOver = o.HandedOver
	stored.LastDispatchSeq = o.Seq
	stored.Ancestry = ancestry
	if err := a.engine.WriteIssue(ctx, tx, stored); err != nil {
		return fmt.Errorf("record observation of %s: %w", stored.Key, err)
	}
	return nil
}

func (a *Admission) lockListedIssue(ctx context.Context, tx pgx.Tx, stored record.Issue) (bool, error) {
	stands, err := a.store.LockCurrentIssue(ctx, tx, stored)
	if err != nil || !stands {
		return false, err
	}
	stopped, err := readAdmissionStop(ctx, tx, stored.Key)
	return stopped == (stored.StoppedBy != ""), err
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
	stored.ResumedGoalSpec, err = a.engine.GoalSpecOnReturn(ctx, tx, stored)
	if err != nil {
		return err
	}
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
			if err := a.giveBackFinishedTreeSlot(ctx, tx, stored.Key, oldTree); err != nil {
				return err
			}
		}
		if stored.Ancestry, err = a.engine.Ancestry(ctx, tx, stored, o.Ancestry); err != nil {
			return fmt.Errorf("read whether re-admitted %s ran as a tree of its own: %w", stored.Key, err)
		}
	}
	stored.Generation++
	stored.TreeGeneration = stored.Generation
	stored.ReadmittedGeneration, stored.ReadmittedSeq = stored.Generation, o.ReadmittedSeq
	stored.NextChange, stored.MergerCompletionOwed = 0, false
	stored.Status, stored.DispatchStatus = "todo", cmp.Or(o.Shown, "todo")
	if o.ActiveReopen {
		stored.Status, stored.DispatchStatus = o.Status, o.Shown
	}
	stored.TodoMoveSeq = max(stored.TodoMoveSeq, o.TodoMove)
	stored.Rank = o.Rank
	stored.ShowPriority(o.Priority, o.Resolved, o.PrioritySeq)
	stored.LingerUntil = nil
	stored.LastDispatchSeq = o.Seq
	written := stored
	if orphan {
		if err := a.store.CarryPlan(ctx, tx, stored.Key, oldGeneration, stored.Generation, true); err != nil {
			return fmt.Errorf("carry the plan to re-admitted orphan %s: %w", stored.Key, err)
		}
	}
	if err := a.engine.WriteIssue(ctx, tx, written); err != nil {
		return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
	}
	if err := a.carryOpenDefects(ctx, tx, stored.Key, oldGeneration, stored.Generation, orphan); err != nil {
		return err
	}
	if err := a.engine.EndOpenRetro(ctx, tx, stored, record.RetroEndTodo); err != nil {
		return fmt.Errorf("end the open retro of re-admitted %s: %w", stored.Key, err)
	}
	if !o.OnlyLeavesTree {
		if err := record.ForgetPodFailures(ctx, tx, stored.Key); err != nil {
			return fmt.Errorf("record re-admission %s: %w", stored.Key, err)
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
	if err := KeepStaleApproval(ctx, tx, a.store, a.engine.GatedSteps(), stored); err != nil {
		return err
	}
	return a.engine.ClearTreeGeneration(ctx, tx, stored.Tree, oldGeneration, a.now())
}

func (a *Admission) carryOpenDefects(ctx context.Context, tx pgx.Tx, key string, from, generation uint64, keepsPlan bool) error {
	open, err := a.store.OpenDefects(ctx, tx, key)
	if err != nil {
		return fmt.Errorf("read the open defects of re-admitted %s: %w", key, err)
	}
	byTask := map[string][]int64{}
	for _, defect := range open {
		if defect.Kind != record.DefectKindRequest && defect.Kind != record.DefectKindDefect {
			continue
		}
		task := ""
		if keepsPlan && defect.CarriedBy == from {
			task = defect.CarriedTask
		}
		byTask[task] = append(byTask[task], defect.ID)
	}
	for _, task := range slices.Sorted(maps.Keys(byTask)) {
		if err := a.store.CarryDefects(ctx, tx, key, generation, task, byTask[task]); err != nil {
			return fmt.Errorf("carry the open requests and defects of re-admitted %s to generation %d: %w", key, generation, err)
		}
	}
	return nil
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
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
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

// giveBackFinishedTreeSlot gives back the slot that a member, re-admitted with no run to carry, holds in the
// tree it leaves, where that tree no longer runs because its root lingers or ended. The root's close gives
// back every slot of its tree at the next pass (releaseSlots). A pass that finds the member locked or
// rewritten by the end of the linger leaves it to the pass after, so the hand-over can come first. The member
// then takes its place in the waiting line as a root of its own, as it does where the pass came first. A
// member that leaves a tree that still runs keeps its slot.
func (a *Admission) giveBackFinishedTreeSlot(ctx context.Context, tx pgx.Tx, member, tree string) error {
	root, err := a.store.Issue(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("read the root of the tree %s leaves: %w", member, err)
	}
	var left record.Issue
	if root != nil {
		live, err := record.TreeLive(ctx, a.store, tx, *root, a.engine.GatedSteps())
		if err != nil {
			return fmt.Errorf("read whether the tree %s leaves runs: %w", member, err)
		}
		if live {
			return nil
		}
		left = *root
	}
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
	own, err := a.store.SlottedIssues(ctx, tx, a.project)
	if err != nil {
		return fmt.Errorf("list this project's slotted issues: %w", err)
	}
	if !slices.ContainsFunc(own, func(issue record.Issue) bool { return issue.Key == member }) {
		return nil
	}
	if err := a.store.ReleaseSlot(ctx, tx, member); err != nil {
		return fmt.Errorf("release the slot %s holds in the tree it leaves: %w", member, err)
	}
	inUse := len(own) - 1
	a.logSlot(ctx, "released", member, inUse)
	var moves passMoves
	moves.take(member, releaseReason(record.Issue{Key: member, Tree: tree}, left, false), inUse)
	a.logPassMoves(ctx, &moves)
	return nil
}

// KeepStaleApproval decides, for a root that is admitted again as root, on the approval of each gated step
// that has a gate: it keeps one that a person gave below its document's latest version for the new run, and
// drops one that the gate no longer bears out. A step without a gate says nothing about its approval, so
// the one that an earlier run owes stays owed. Where steps is empty, the deployment has no gated step, so it
// decides on every step and drops the approval. ClearTreeGeneration clears the gates after it.
func KeepStaleApproval(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) error {
	decided := record.DesignSteps()
	var stale *record.KeptApproval
	if len(steps) > 0 {
		gates, err := store.GatesOf(ctx, tx, root.Key)
		if err != nil {
			return fmt.Errorf("read the gate of re-admitted %s: %w", root.Key, err)
		}
		decided = nil
		for _, step := range record.TreeSteps(steps, gates) {
			gate, ok := gates[step]
			if !ok {
				continue
			}
			decided = append(decided, step)
			if approved := gate.ApprovedByPerson(); stale == nil && approved != nil && approved.Version < gate.LatestVersion &&
				!record.GateOpen(record.CloseBasis(gate)) {
				stale = &record.KeptApproval{Step: step, Artifact: gate.ArtifactID, Approved: approved.Version, Latest: gate.LatestVersion}
			}
		}
	}
	for _, step := range decided {
		if err := record.MarkApprovalDecided(ctx, tx, store, root, step); err != nil {
			return err
		}
	}
	switch {
	case stale != nil:
		return store.KeepReadmittedApproval(ctx, tx, root.Key, *stale)
	case len(steps) == 0:
		return store.DropReadmittedApproval(ctx, tx, root.Key)
	default:
		return store.DropReadmittedApprovalOf(ctx, tx, root.Key, decided)
	}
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
		if store.InAdmission(ctx) {
			stands, err := a.lockOrOwePass(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
			if !stands {
				continue
			}
			if facts.StoppedIssues[issue.Key] && running && !root.Lingers() && facts.KeepsSlot(issue) {
				stopped, err := readAdmissionStop(ctx, tx, issue.Key)
				if err != nil {
					return nil, err
				}
				if !stopped {
					continue
				}
			}
		}
		if err := a.store.ReleaseSlot(ctx, tx, issue.Key); err != nil {
			return nil, fmt.Errorf("release the slot of %s: %w", issue.Key, err)
		}
		inUse--
		released = append(released, issue.Key)
		a.logSlot(ctx, "released", issue.Key, inUse)
		reason := releaseReason(issue, root, running)
		if facts.StoppedIssues[issue.Key] {
			reason = record.TakenOutOfWork
		}
		moves.take(issue.Key, reason, inUse)
	}
	for _, issue := range issues {
		if issue.ReleasedForWaitAt == nil {
			continue
		}
		_, running := live[issue.Tree]
		if facts.NeedsSlot(issue, byKey[issue.Tree], running) {
			continue
		}
		if store.InAdmission(ctx) {
			stands, err := a.lockOrOwePass(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
			if !stands {
				continue
			}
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
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	var released []string
	for _, slot := range own {
		waits, waiting := facts.Waits[slot.Issue]
		if !waiting {
			continue
		}
		nativeWait, err := a.hasStandingTaskWait(ctx, tx, byKey[slot.Issue])
		if err != nil {
			return released, err
		}
		if nativeWait {
			continue
		}
		reason := waitReason(slot.Issue, waits, facts)
		if reason == record.TakenChildrenWait || len(waits.Issues) == 0 {
			typed, err := hasTaskCustody(ctx, tx, slot.Issue)
			if err != nil {
				return released, err
			}
			if typed {
				if len(waits.Issues) == 0 {
					continue
				}
				allowed, err := taskWaitReleaseAllowed(ctx, tx, slot.Issue)
				if err != nil {
					return released, err
				}
				if !allowed {
					continue
				}
			}
		}
		if store.InAdmission(ctx) {
			stands, err := a.lockOrOwePass(ctx, tx, byKey[slot.Issue])
			if err != nil {
				return released, err
			}
			if !stands {
				continue
			}
		}
		at := a.now()
		if err := a.store.ReleaseSlotForWait(ctx, tx, slot.Issue, at); err != nil {
			return released, fmt.Errorf("release the slot of %s for what it waits on: %w", slot.Issue, err)
		}
		if reason == record.TakenDeclaredWait {
			if err := a.store.MarkDeclaredWaitRelease(ctx, tx, slot.Issue, at); err != nil {
				return released, err
			}
		}
		inUse--
		released = append(released, slot.Issue)
		a.logSlot(ctx, "released", slot.Issue, inUse)
		moves.take(slot.Issue, reason, inUse)
	}
	return released, nil
}

func (a *Admission) childrenWaits(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot, facts record.LineFacts,
	held func(string) bool,
) (bool, error) {
	var parents []record.Issue
	for _, issue := range issues {
		if _, open := facts.StartedParentWaits[issue.Key]; open || issue.WaitsOnChildren() {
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
	pending, err := a.readSlotReservations(ctx, tx)
	if err != nil {
		return record.Slot{}, err
	}
	slot := record.Slot{Issue: issue.Key, Index: nextSlotIndex(pending.withSlots(slots)), AdmittedAt: now}
	return a.putAdmissionSlot(ctx, tx, issue, slot)
}

func (a *Admission) putAdmissionSlot(ctx context.Context, tx pgx.Tx, issue record.Issue, slot record.Slot) (record.Slot, error) {
	if err := a.store.PutSlot(ctx, tx, slot); err != nil {
		return record.Slot{}, fmt.Errorf("put admission slot for %s: %w", issue.Key, err)
	}
	if issue.ReleasedForWaitAt != nil {
		if err := a.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
			return record.Slot{}, fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
		}
	}
	a.readTaskAfterCommit(ctx, issue.Key)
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
		pending, err := a.readSlotReservations(ctx, tx)
		if err != nil {
			return false, err
		}
		if _, reserved := pending[issue.Key]; reserved {
			continue
		}
		if store.InAdmission(ctx) {
			stands, err := a.lockOrOwePass(ctx, tx, issue)
			if err != nil {
				return false, err
			}
			if !stands {
				continue
			}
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

func (a *operation) settleRetainedTrees(ctx context.Context, tx pgx.Tx, respectHolds bool, held func(string) bool) error {
	read, err := a.adoptQueuedRoots(ctx, tx, respectHolds)
	if err != nil {
		return err
	}
	refresh := func(changed bool, err error) error {
		if err != nil || !changed {
			return err
		}
		read, err = a.readPass(ctx, tx)
		return err
	}
	_, changed, err := a.engine.ReconcileAwaiting(ctx, tx, a.project, read.issues, held)
	if err := refresh(changed, err); err != nil {
		return fmt.Errorf("reconcile the roots waiting on a person: %w", err)
	}
	if err := refresh(a.childrenWaits(ctx, tx, read.issues, read.slots, read.facts, held)); err != nil {
		return err
	}
	if err := refresh(a.finishFencedStarts(ctx, tx, read.issues, read.facts)); err != nil {
		return err
	}
	if err := refresh(a.releaseUnslotted(ctx, tx, read.issues, record.LiveRoots(read.issues, read.facts), read.facts.ChildWaits, respectHolds)); err != nil {
		return err
	}
	_, err = a.returnMembersOfRunningTrees(ctx, tx, read.issues, read.slots, read.facts, held)
	return err
}

// ReconcileRetainedTrees settles the retained tree work under admission's facts: each retained listing as a fact of
// its own (reconcileRetainedListings), then the retained trees as one more fact. A listing that failed stays retained
// for the next owed pass, up to retainedListingTries failures in a row.
func (a *Admission) ReconcileRetainedTrees(ctx context.Context, tx pgx.Tx) error {
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
	paused, err := a.paused(ctx, tx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	listings := maps.Clone(a.retainedListings)
	a.mu.Unlock()
	inputs, failed, err := a.reconcileRetainedListings(ctx, tx, listings)
	if err != nil {
		return err
	}
	ctx, settle := intake.OpenSettlers(ctx, a)
	op := &operation{Admission: a}
	if !paused {
		if err := op.settleRetainedTrees(ctx, tx, true, func(key string) bool { return a.held(key) || a.catchingUpFor(key) }); err != nil {
			return err
		}
	} else {
		a.keepUnadopted(ctx, nil)
	}
	if len(listings) != 0 {
		if err := op.observeRank(ctx, tx, inputs...); err != nil {
			return err
		}
		afterCommitBeforeNextFact(ctx, func() { a.clearRetainedListings(listings, failed) })
	}
	return settle(ctx, tx)
}

type RetainedAdmissionWork struct {
	Settle        bool
	PromoteMember bool
}

func queuedRootOwesMembers(issue record.Issue, facts record.LineFacts) bool {
	return issue.MembersOwed && ((issue.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree)) ||
		record.QueuedRoot(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]))
}

func (a *Admission) RetainedWork(ctx context.Context, tx pgx.Tx) (RetainedAdmissionWork, error) {
	issues, _, facts, err := a.reread(ctx, tx)
	if err != nil {
		return RetainedAdmissionWork{}, err
	}
	settle := len(facts.StartedParentWaits) != 0 || slices.ContainsFunc(facts.OwedRows, func(start record.OwedStart) bool {
		return start.Role != claim.RoleArchitect
	})
	a.mu.Lock()
	settle = settle || len(a.retainedListings) != 0 || len(a.leftQueued) != 0
	a.mu.Unlock()
	live := record.LiveRoots(issues, facts)
	for _, issue := range issues {
		root := claim.IsTreeRoot(issue.Key, issue.Tree)
		queuedRoot := issue.Status == "todo" && root
		declaredWait := root && issue.Phase == phase.Admitted && issue.DeclaredSeq != 0
		if queuedRootOwesMembers(issue, facts) {
			return RetainedAdmissionWork{Settle: true, PromoteMember: true}, nil
		}
		settle = settle || declaredWait || issue.AwaitingPerson() || issue.WaitsOnChildren() || issue.MembersOwed ||
			queuedRoot && issue.Parent != nil || a.unslotted(issue, live, facts.ChildWaits)
	}
	return RetainedAdmissionWork{Settle: settle}, nil
}

func (a *operation) observePendingRank(ctx context.Context, tx pgx.Tx) error {
	if a.pendingRank == nil {
		return nil
	}
	fact := a.pendingRank
	a.pendingRank = nil
	return a.observeRankFact(ctx, tx, fact)
}

func (a *operation) keepVisibleBlockers(ctx context.Context, tx pgx.Tx) error {
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	if len(readings) == 0 {
		return nil
	}
	kept, err := a.store.VisibleBlockers(ctx, tx, a.project)
	if err != nil {
		return err
	}
	seen := make(map[string]record.VisibleBlockers, len(kept)+len(readings))
	maps.Copy(seen, kept)
	a.mu.Lock()
	rereadsMade := a.rereadsMade
	a.mu.Unlock()
	for key, read := range readings {
		if read.err == nil && (read.revision < seen[key].Revision || read.rereadsAsked < rereadsMade) {
			continue
		}
		switch {
		case read.fromOlderWire():
			delete(seen, key)
		case read.err == nil:
			seen[key] = record.VisibleBlockers{
				Revision: read.revision, Keys: read.visibleBlockers,
				ReadyTaskWork: read.readyTaskWork && read.facts.Eligible, BoundParent: read.boundParent,
			}
		}
	}
	same := func(a, b record.VisibleBlockers) bool {
		return a.Revision == b.Revision && slices.Equal(a.Keys, b.Keys) &&
			a.ReadyTaskWork == b.ReadyTaskWork && a.BoundParent == b.BoundParent
	}
	if maps.EqualFunc(seen, kept, same) {
		return nil
	}
	recorded, err := a.store.IssuesOf(ctx, tx, a.project, slices.Sorted(maps.Keys(seen)))
	if err != nil {
		return err
	}
	shown := make(map[string]record.VisibleBlockers, len(recorded))
	for _, issue := range recorded {
		if !record.OutOfWorkflow(issue.Status) {
			shown[issue.Key] = seen[issue.Key]
		}
	}
	if maps.EqualFunc(shown, kept, same) {
		return nil
	}
	return a.store.PutVisibleBlockers(ctx, tx, a.project, shown)
}

func (a *operation) promoteHolds(ctx context.Context, tx pgx.Tx, respectHolds bool, kind signals.PassKind) (admitted int, released []string, err error) {
	var moves passMoves
	defer a.logPassMoves(ctx, &moves)
	heldKeys := a.catchingUpFor
	if respectHolds {
		heldKeys = func(key string) bool { return a.held(key) || a.catchingUpFor(key) }
	}
	if !store.InAdmission(ctx) {
		if paused, err := a.paused(ctx, tx); err != nil {
			return 0, nil, err
		} else if !paused {
			if err := a.settleRetainedTrees(ctx, tx, respectHolds, heldKeys); err != nil {
				return 0, nil, err
			}
		}
	} else {
		a.unadopted = a.leftUnadopted()
	}
	if err := store.LockAdmission(ctx, tx); err != nil {
		return 0, nil, err
	}
	pending, refused, err := a.settleSlotReservations(ctx, tx)
	if err != nil {
		return 0, nil, err
	}
	checked, _ := ctx.Value(taskGrantChecksKey{}).(map[string]int64)
	if err := a.observePendingRank(ctx, tx); err != nil {
		return 0, nil, err
	}
	if err := a.keepVisibleBlockers(ctx, tx); err != nil {
		return 0, nil, err
	}
	run := a.beginPass(ctx, !store.InAdmission(ctx))
	defer func() {
		if run != nil {
			run.admitted += admitted
			run.released += len(released)
		}
	}()
	paused, err := a.paused(ctx, tx)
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
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return 0, nil, err
	}
	issues, slots, facts := read.issues, read.slots, read.facts
	if run != nil && store.InAdmission(ctx) {
		run.report.DeferredMembers = slices.ContainsFunc(issues, func(issue record.Issue) bool {
			return queuedRootOwesMembers(issue, facts)
		})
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
	rows, facts, line, dropped, err := a.judgeAdmissionLine(ctx, tx, issues, slots, pending, facts, nil)
	if err != nil {
		return 0, released, err
	}
	refreshLine := func() error {
		var err error
		if read, err = a.readPass(ctx, tx); err != nil {
			return err
		}
		issues, slots = read.issues, read.slots
		rows, facts, line, dropped, err = a.judgeAdmissionLine(ctx, tx, issues, slots, pending, read.facts, rows)
		return err
	}
	read.slots = slots
	judgement := a.judged(read, rows, facts, line, dropped)
	waiting, err := a.releaseSlotsForWaits(ctx, tx, issues, slots, facts, &moves)
	if err != nil {
		return 0, append(released, waiting...), err
	}
	released = append(released, waiting...)
	if len(waiting) > 0 {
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
	if err := a.tellStalledTrees(ctx, tx, judgement, gate); err != nil {
		return 0, released, err
	}
	if !facts.RankCurrent {
		if err := a.needRank(ctx, tx, judgement); err != nil {
			return 0, released, err
		}
		if !facts.RankFallback {
			line = pending.rankedPrefix(line, facts.RankRanked)
		}
	} else if facts.RankRefresh {
		a.askRank(ctx, rankAskOf(a.project, judgement))
	}
	if a.cap <= 0 {
		return 0, released, nil
	}
	defer func() {
		for _, reservation := range pending {
			if reservation.Project == a.project {
				a.fact.owes = true
				break
			}
		}
	}()
	waits := a.readWaits()
	if !facts.RankCurrent && !facts.RankFallback {
		waits.stop(judgement.line[len(rankedAdmissionPrefix(judgement.line, facts.RankRanked)):])
	}
	for {
		stopped := false
		rule := facts.Rule.OrMain()
		held := record.HoldersOf(issues, pending.withSlots(slots))
		opened, resumed := false, false
		moves.round()
		for at, candidate := range line {
			issue := candidate.Issue
			place := at + 1
			reservation, reserved := pending[issue.Key]
			if refused[issue.Key] || heldKeys(issue.Key) || facts.StoppedIssues[issue.Key] || slices.Contains(a.unadopted, issue.Key) {
				moves.pass(candidate, place, record.PassedHeldKey)
				waits.stop(line[at : at+1])
				continue
			}
			canonical := a.readsTaskAdmission(candidate)
			if !canonical || candidate.Kind == record.LineWaitingOnIssue {
				on := blockers.LineWaitsOn(rows, candidate)
				waits.reach(issue.Key, on)
				if len(on) > 0 {
					moves.pass(candidate, place, record.PassedWaits)
					continue
				}
			}
			if candidate.WaitingOn != "" {
				moves.pass(candidate, place, record.PassedDeclaredWait)
				continue
			}
			if candidate.Kind == record.LineWaitingOnIssue && issue.ReleasedForWaitAt != nil {
				standing, err := a.taskWaitHoldsReturn(ctx, tx, issue)
				if err != nil {
					return admitted, released, err
				}
				if standing {
					moves.pass(candidate, place, record.PassedDeclaredWait)
					continue
				}
			}
			takes := slotFor(candidate, facts)
			if reason := a.capHold(candidate, held, facts, gate); !reserved && reason != "" {
				if takes && rule.StartsOutsideCap(issue) {
					a.logOnCommit(ctx, P0BoundRefusalLine, "issue", issue.Key, "p0_holders", held.P0, "p0_bound", boundWords(gate.p0Bound),
						"other_holders", held.Capped, "cap", a.cap)
				}
				moves.pass(candidate, place, reason)
				continue
			}
			if canonical {
				read, known := knownTaskAdmission(ctx, issue)
				if !known {
					if candidate.Kind == record.LineAnswered {
						_, stale := taskAdmissionReadOf(ctx, issue.Key)
						a.oweAnsweredRead(ctx, issue.Key, stale)
						moves.pass(candidate, place, record.PassedHeldKey)
						waits.stop(line[at : at+1])
						continue
					}
					if kind != signals.PassTick {
						pg.OnCommit(ctx, func() { a.taskAdmissionOwed(issue.Key) })
					}
					moves.pass(candidate, place, record.PassedHeldKey)
					waits.stop(line[at:])
					stopped = true
					break
				}
				current := read.facts
				if read.err == nil || dispatch.Missing(read.err) {
					a.answeredReadServed(issue.Key)
				}
				switch {
				case dispatch.NoRouteAtV2(read.err):
					current.BlockedBy = blockers.LineWaitsOn(rows, candidate)
					current.Eligible = len(current.BlockedBy) == 0
				case read.err != nil:
					current = dispatch.WorkflowAdmission{}
					if !dispatch.Missing(read.err) {
						a.log.Warn("could not read current admission", "issue", issue.Key, "error", read.err)
						if candidate.Kind == record.LineAnswered {
							a.oweAnsweredRead(ctx, issue.Key, true)
						} else {
							a.readTaskAfterCommit(ctx, issue.Key)
						}
					}
				case candidate.Kind == record.LineAnswered && candidate.Holds:
					current = dispatch.WorkflowAdmission{Eligible: read.canResumeInSlot}
				case candidate.Kind == record.LineAnswered:
					current.Eligible = current.Eligible && read.canResumeInSlot
				}
				waits.reach(issue.Key, current.BlockedBy)
				if !current.Eligible {
					moves.pass(candidate, place, record.PassedWaits)
					continue
				}
			}
			if candidate.Kind == record.LineFirstPhase && issue.Status == "todo" && issue.Key != issue.Tree && !issue.HandedOver {
				read, known := knownTaskAdmission(ctx, issue)
				if !known {
					a.readTaskAfterCommit(ctx, issue.Key)
					continue
				}
				if read.parent == "" || read.parent != intake.ParentKey(issue.Parent) {
					continue
				}
			}
			if reserved {
				read, known := knownTaskAdmission(ctx, issue)
				if !takes || !canonical || !known || read.err != nil || checked[reservation.ID] <= 0 ||
					read.revision != checked[reservation.ID] ||
					(reservation.MoveToActive && (read.status != "in_progress" || !read.canResumeInSlot)) {
					moves.pass(candidate, place, record.PassedHeldKey)
					continue
				}
			} else if takes && canonical && a.taskGrantCurrent != nil {
				read, _ := knownTaskAdmission(ctx, issue)
				if read.err == nil && !(candidate.Kind == record.LineQueuedRoot && store.InAdmission(ctx) && issue.MembersOwed) {
					if candidate.Kind == record.LineQueuedRoot {
						reason, err := a.reserveTreeHold(ctx, tx, issue)
						if err != nil {
							return admitted, released, err
						}
						if reason != "" {
							moves.pass(candidate, place, reason)
							continue
						}
					}
					stands, err := a.lockOrOwePass(ctx, tx, issue)
					if err != nil {
						return admitted, released, err
					}
					if !stands {
						moves.pass(candidate, place, record.PassedHeldKey)
						waits.stop(line[at:])
						stopped = true
						break
					}
					slot := record.Slot{Issue: issue.Key, Index: nextSlotIndex(pending.withSlots(slots)), AdmittedAt: a.now()}
					r, err := a.store.ReserveAdmissionSlot(ctx, tx, issue, slot, read.revision, read.status == "todo")
					if err != nil {
						return admitted, released, err
					}
					pending[issue.Key] = r
					held.Add(issue)
					a.fact.wrote = true
					moves.pass(candidate, place, record.PassedHeldKey)
					continue
				}
			}
			if candidate.Kind == record.LineQueuedRoot {
				if store.InAdmission(ctx) && issue.MembersOwed {
					a.fact.owes = true
					moves.pass(candidate, place, record.PassedHeldKey)
					continue
				}
				if err := a.openQueuedRoot(ctx, tx, issue, store.InAdmission(ctx) || candidate.ReadyTaskWork); err != nil {
					if errors.Is(err, errRootLeft) {
						a.fact.owes = true
						moves.pass(candidate, place, record.PassedHeldKey)
						waits.stop(line[at:])
						stopped = true
						break
					}
					if reserved && (errors.Is(err, treelifecycle.ErrCleanupReserved) || errors.Is(err, treelifecycle.ErrAuthorityHeld)) {
						if err := a.store.ReleaseAdmissionReservation(ctx, tx, reservation); err != nil {
							return admitted, released, err
						}
						delete(pending, issue.Key)
						refused[issue.Key] = true
						held = record.HoldersOf(issues, pending.withSlots(slots))
					}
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
			}
			if store.InAdmission(ctx) && candidate.Kind != record.LineQueuedRoot {
				stands, err := a.lockOrOwePass(ctx, tx, issue)
				if err != nil {
					return admitted, released, err
				}
				if !stands {
					moves.pass(candidate, place, record.PassedHeldKey)
					waits.stop(line[at:])
					stopped = true
					break
				}
			}
			if (store.InAdmission(ctx) || candidate.ReadyTaskWork) && candidate.Kind != record.LineQueuedRoot {
				stoppedByIssue, err := readAdmissionStop(ctx, tx, issue.Key)
				if err != nil {
					return admitted, released, err
				}
				if stoppedByIssue {
					moves.pass(candidate, place, record.PassedHeldKey)
					continue
				}
			}
			if candidate.Kind == record.LineAnswered {
				if store.InAdmission(ctx) {
					current, err := a.store.Issue(ctx, tx, issue.Key)
					if err != nil {
						return admitted, released, fmt.Errorf("reread answered root %s for admission: %w", issue.Key, err)
					}
					if current == nil || !current.Answered() {
						moves.pass(candidate, place, record.PassedNotResumable)
						continue
					}
					issue = *current
				}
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
			if issue.Key != issue.Tree {
				moves.pass(candidate, place, record.PassedHeldKey)
				continue
			}
			now := a.now()
			if err := a.openPromotedFlowRun(ctx, tx, candidate, now); err != nil {
				return admitted, released, err
			}
			if takes {
				var slot record.Slot
				var err error
				if reserved {
					if err = a.store.ReleaseAdmissionReservation(ctx, tx, reservation); err != nil {
						return admitted, released, err
					}
					slot, err = a.putAdmissionSlot(ctx, tx, issue, reservation.Slot)
					delete(pending, issue.Key)
				} else {
					slot, err = a.grantSlot(ctx, tx, issue, slots, now)
					held.Add(issue)
				}
				if err != nil {
					return admitted, released, err
				}
				slots = append(slots, slot)
				a.logSlot(ctx, "taken", issue.Key, held.Total())
				moves.give(issue.Key, candidate.Kind, held.Total())
				if rule.StartsOutsideCap(issue) {
					a.logOnCommit(ctx, P0StartLine, "issue", issue.Key, "p0_holders", held.P0, "other_holders", held.Capped,
						"cap", a.cap, "p0_bound", boundWords(gate.p0Bound))
				}
			}
			statusAlreadyMoved := reserved && reservation.MoveToActive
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
				wait := *issue.Awaiting
				writeInProgress := issue.Status == "todo"
				issue.OwnState, issue.Awaiting = record.IssueAdmitted, nil
				if writeInProgress {
					issue.Status = "in_progress"
				}
				issue.Ancestry = nil
				if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
				}
				if writeInProgress && !statusAlreadyMoved {
					if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
						return admitted, released, err
					}
				}
				if err := a.engine.ResumeAwaitedRoot(ctx, tx, issue, wait); err != nil {
					return admitted, released, fmt.Errorf("resume %s after a person's answer: %w", issue.Key, err)
				}
				if !takes {
					a.readTaskAfterCommit(ctx, issue.Key)
				}
				opened = opened || facts.MembersEnter(issue.Tree)
			case record.LineQueuedRoot:
				carriedSlot := candidate.Holds && issue.HandedOverFrom != "" && issue.Phase == phase.Implementing
				writeInProgress := issue.Status == "todo"
				if writeInProgress {
					issue.Status = "in_progress"
				}
				issue.Ancestry = nil
				issue.HandedOverFrom = ""
				if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
				}
				if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
					return admitted, released, err
				}
				if writeInProgress && !statusAlreadyMoved {
					if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
						return admitted, released, err
					}
				}
				if !record.OnNextChange(issue) {
					if err := a.store.StartHandout(ctx, tx, issue.Key); err != nil {
						return admitted, released, fmt.Errorf("record admitted issue %s: %w", issue.Key, err)
					}
				}
				if err := a.engine.StartPromotedArchitect(ctx, tx, issue); err != nil {
					return admitted, released, fmt.Errorf("start the architect of %s: %w", issue.Key, err)
				}
				if !store.InAdmission(ctx) {
					if err := a.returnOwedMembers(ctx, tx, issue, issues, facts.OwedRows, carriedSlot, now); err != nil {
						return admitted, released, err
					}
				} else {
					for _, member := range issues {
						if member.Tree == issue.Tree && member.Key != issue.Key && !record.OutOfWorkflow(member.Status) {
							a.readTaskAfterCommit(ctx, member.Key)
						}
					}
				}
				opened = opened || facts.MembersEnter(issue.Tree)
			case record.LineFirstPhase:
				// A child Dispatch's parent-status rule reopened keeps the rule's active status (R48).
				activeReopen := issue.ActiveReadmission()
				if issue.Key != issue.Tree && (issue.Status == "todo" || statusAlreadyMoved || activeReopen) && (takes || candidate.Holds) {
					if !activeReopen {
						issue.Status = "in_progress"
					}
					if err := a.engine.WriteIssue(ctx, tx, issue); err != nil {
						return admitted, released, fmt.Errorf("record admitted child %s: %w", issue.Key, err)
					}
					if err := a.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
						return admitted, released, err
					}
					if !statusAlreadyMoved && !activeReopen {
						if err := a.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""), now); err != nil {
							return admitted, released, err
						}
					}
					if err := a.engine.StartAdmittedChildArchitect(ctx, tx, issue); err != nil {
						return admitted, released, fmt.Errorf("start the architect of admitted child %s: %w", issue.Key, err)
					}
					a.logOnCommit(ctx, "admission: a child was admitted and its architect is queued", "issue", issue.Key, "tree", issue.Tree,
						"waited_on", rows[issue.Key].Blockers)
				}
				if !takes {
					a.readTaskAfterCommit(ctx, issue.Key)
				}
			}
			admitted++
		}
		if stopped || !opened && !resumed {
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
				line = pending.rankedPrefix(line, facts.RankRanked)
				waits.stop(judgement.line[len(rankedAdmissionPrefix(judgement.line, facts.RankRanked)):])
			}
		}
	}
	a.logWaits(ctx, waits)
	if run != nil && run.repairs {
		unread, err := a.resumeSlottedEntries(ctx, tx, issues, slots, facts)
		if err != nil {
			return admitted, released, err
		}
		if unread && !a.fact.owedPass {
			a.fact.owes, a.fact.repairs = true, true
		}
	}
	return admitted, released, nil
}

var errRootLeft = errors.New("another transaction changed or stopped the root after the pass read it")

func (a *Admission) openQueuedRoot(ctx context.Context, tx pgx.Tx, root record.Issue, stops bool) error {
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return err
	}
	return pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
		lifecycle, err := a.store.OpenTreeLifecycle(ctx, tx, project, root.Tree, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return err
		}
		if store.InAdmission(ctx) {
			stands, err := a.store.LockCurrentIssue(ctx, tx, root)
			if err != nil {
				return err
			}
			if !stands {
				return errRootLeft
			}
		}
		if stops {
			stopped, err := readAdmissionStop(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			if stopped {
				return errRootLeft
			}
		}
		if !lifecycle.Created {
			return nil
		}
		return a.drawExperiments(ctx, tx, root.Tree, config.ExperimentTree, time.Time{})
	})
}

func rankedAdmissionPrefix(line []record.LineEntry, ranked int) []record.LineEntry {
	prefix := line[:ranked]
	if slices.ContainsFunc(line[ranked:], func(entry record.LineEntry) bool { return entry.ReadyTaskWork }) {
		if at := slices.IndexFunc(prefix, func(entry record.LineEntry) bool { return entry.Part == record.PartStarting }); at >= 0 {
			prefix = prefix[:at]
		}
	}
	return prefix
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
	facts, err := record.ReadLineFactsUnder(ctx, tx, a.store, a.project, issues, a.engine.GatedSteps(), a.engine.SlotRule())
	if err != nil {
		return facts, err
	}
	rows, err := tx.Query(ctx, `select i.key, i.stopped_by <> '', c.issue is not null from issues i
		left join task_issue_custody c on c.issue = i.key
		where i.project = $1 and (i.stopped_by <> '' or c.issue is not null)`, a.project)
	if err != nil {
		return facts, fmt.Errorf("read stopped issues and native teams for admission: %w", err)
	}
	facts.StoppedIssues = make(map[string]bool)
	facts.NativeTaskIssues = make(map[string]bool)
	defer rows.Close()
	for rows.Next() {
		var key string
		var stopped, native bool
		if err := rows.Scan(&key, &stopped, &native); err != nil {
			return facts, fmt.Errorf("read the admission stop and team: %w", err)
		}
		facts.StoppedIssues[key] = stopped
		facts.NativeTaskIssues[key] = native
	}
	if err := rows.Err(); err != nil {
		return facts, fmt.Errorf("read stopped issues and native teams for admission: %w", err)
	}
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	judged := a.carriedTaskReads(readings, issues)
	a.judgedTaskReads.Store(&judged)
	a.suppressImplicitChildWaits(context.WithValue(ctx, taskAdmissionReadKey{}, judged), &facts, issues)
	return facts, nil
}

func (a *Admission) carriedTaskReads(readings map[string]taskAdmissionRead, issues []record.Issue) map[string]taskAdmissionRead {
	previous := a.judgedTaskReads.Load()
	judged := make(map[string]taskAdmissionRead, len(issues))
	for _, issue := range issues {
		if read, found := readings[issue.Key]; found {
			judged[issue.Key] = read
		} else if previous != nil {
			if read, found := (*previous)[issue.Key]; found {
				judged[issue.Key] = read
			}
		}
	}
	return judged
}

// SuppressImplicitChildWaits removes from facts the waits on open children that admission does not judge
// (record.LineFacts.SuppressImplicitChildWaits), by the last Dispatch read of each live issue that live
// admission judged with, which a pass that reads no Dispatch carries on: those of every issue it reads through
// the task workflow, unless that read found Dispatch without the workflow route or a plan whose tasks name no
// role (taskAdmissionRead.fromOlderWire). The state's projection applies it to the facts it shows
// (projection.Inputs), whose request holds no read of Dispatch.
func (a *Admission) SuppressImplicitChildWaits(ctx context.Context, facts *record.LineFacts, issues []record.Issue) {
	if judged := a.judgedTaskReads.Load(); judged != nil {
		ctx = context.WithValue(ctx, taskAdmissionReadKey{}, *judged)
	}
	a.suppressImplicitChildWaits(ctx, facts, issues)
}

func (a *Admission) suppressImplicitChildWaits(ctx context.Context, facts *record.LineFacts, issues []record.Issue) {
	if a.taskAdmission == nil {
		return
	}
	facts.TaskTrees, facts.ApprovedTrees = make(map[string]bool), make(map[string]bool)
	mark := func(root record.Issue) {
		if runsAsTasks(ctx, root) {
			facts.TaskTrees[root.Key] = true
		}
		if approvedInDispatch(ctx, root) {
			facts.ApprovedTrees[root.Key] = true
		}
	}
	for _, issue := range issues {
		if !a.usesLegacyChildWaits(ctx, issue) {
			facts.SuppressImplicitChildWaits(issue)
		}
		mark(issue)
	}
	for _, root := range facts.Roots {
		mark(root)
	}
}

// runsAsTasks reports a root whose current Dispatch read shows its work as tasks. A root that
// Dispatch shows on the earlier positional wire, or that this pass could not read, keeps the
// local design gate.
func approvedInDispatch(ctx context.Context, root record.Issue) bool {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return false
	}
	read, known := knownTaskAdmission(ctx, root)
	return known && read.err == nil && read.approved
}

func runsAsTasks(ctx context.Context, root record.Issue) bool {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return false
	}
	read, known := knownTaskAdmission(ctx, root)
	return known && read.err == nil && !read.fromOlderWire()
}

func readAdmissionStop(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var stopped bool
	err := tx.QueryRow(ctx, `select stopped_by <> '' from issues where key = $1 for update`, issue).Scan(&stopped)
	if err != nil {
		return false, fmt.Errorf("check the stop source of %s before changing admission: %w", issue, err)
	}
	return stopped, nil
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

func (a *Admission) TreeCleanupConfirmed() {
	a.owe(true)
}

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
	if !dispatch.ActiveStatus(issue.Status) {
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

func (a *Admission) Held() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending) > 0
}

func (a *Admission) HoldsIssue(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, held := a.pending[key]
	return held
}

// HoldBarrier snapshots the hold version and what the held work waits for.
func (a *Admission) HoldBarrier() (uint64, intake.RecoveryBarrier) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.holds, a.barrier
}

// Retarget makes all held work wait for next, a barrier read after its listings. It does nothing
// where the held work has changed since HoldBarrier answered version and barrier. Of a position read
// before it, only the ack floor can still release the work, where next is of the same source.
func (a *Admission) Retarget(version uint64, barrier, next intake.RecoveryBarrier) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) == 0 || a.holds != version || a.barrier != barrier {
		return false
	}
	a.holds++
	a.barrier = next
	return true
}

type heldSummary struct {
	summary intake.DispatchIssue
	stamp   uint64
}

func (a *Admission) holdDeferred(deferred map[string]intake.DispatchIssue, target intake.RecoveryBarrier) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.barrier = a.barrier.Join(target)
	for key, summary := range deferred {
		a.stamps++
		a.pending[key] = heldSummary{summary: summary, stamp: a.stamps}
	}
	a.holds++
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

func (a *operation) release(ctx context.Context, tx pgx.Tx, position intake.DispatchConsumerPosition) error {
	releasing := a.releasable(position)
	caughtUp := releasing != nil
	if caughtUp {
		issues, err := a.liveIssues(ctx, tx)
		if err != nil {
			return fmt.Errorf("list admission issues: %w", err)
		}
		facts, err := a.lineFacts(ctx, tx, issues)
		if err != nil {
			return err
		}
		live := record.LiveRoots(issues, facts)
		held := make([]intake.DispatchIssue, 0, len(releasing))
		for _, hold := range releasing {
			held = append(held, hold.summary)
		}
		slices.SortFunc(held, func(x, y intake.DispatchIssue) int { return cmp.Compare(x.Key, y.Key) })
		withoutAdmission, err := a.heldListingSequences(ctx, tx, held)
		if err != nil {
			return err
		}
		for _, summary := range parentsFirst(held) {
			var outcome summaryOutcome
			if applied, found := withoutAdmission[summary.Key]; found {
				if a.summaryOutdated(summary, applied) {
					outcome = summaryStale
				}
			} else if outcome, err = a.applySummary(ctx, tx, summary, live, false); err != nil {
				return err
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
	admitted, _, err := a.promoteHolds(ctx, tx, !caughtUp, signals.PassEvent)
	if err != nil || !caughtUp {
		return err
	}
	pg.OnCommit(ctx, func() { a.clearReleased(releasing) })
	return nil
}

func (a *Admission) releasable(position intake.DispatchConsumerPosition) map[string]heldSummary {
	a.mu.Lock()
	defer a.mu.Unlock()
	if position.HoldVersion != a.holds {
		position.CoveredThrough, position.Idle = 0, false
	}
	if len(a.pending) == 0 || !position.Reached(a.barrier) {
		return nil
	}
	return maps.Clone(a.pending)
}

func (a *Admission) clearReleased(releasing map[string]heldSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	changed := false
	for key, applied := range releasing {
		switch hold, held := a.pending[key]; {
		case held && hold.stamp == applied.stamp:
			delete(a.pending, key)
			a.stamps++
		case held:
			changed = true
		}
	}
	if changed {
		a.holds++
	}
	if len(a.pending) == 0 {
		a.barrier = intake.NoBarrier()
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
	owedRows []record.OwedStart, carriedSlot bool, now time.Time,
) error {
	if err := a.startMidPhaseMembers(ctx, tx, root, issues, owedRows, carriedSlot, now); err != nil {
		return err
	}
	if err := a.rereadStrandedChildren(ctx, tx, root, issues); err != nil {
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
	facts record.LineFacts, heldKeys func(string) bool,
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
		if err := a.store.OpenFlowRun(ctx, tx, root, a.now(), "admission", false); err != nil {
			return wrote, err
		}
		if err := a.returnOwedMembers(ctx, tx, root, issues, facts.OwedRows, false, a.now()); err != nil {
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
	owedRows []record.OwedStart, carriedSlot bool, now time.Time,
) error {
	if root.Phase == phase.Held && root.Hold != nil {
		notice, err := workflow.HeldNotice(ctx, a.store, tx, root)
		if err != nil {
			return err
		}
		if err := a.enqueue(ctx, tx, root.Key, notice, now); err != nil {
			return err
		}
	}
	owed := owedStartsByIssue(owedRows)
	wake := func(member record.Issue, carried bool) error {
		if record.OutOfWorkflow(member.Status) || (member.Key != root.Key && member.StoppedBy != "") {
			return nil
		}
		if !carried && member.Phase != phase.Admitted && a.usesLegacyChildWaits(ctx, member) {
			if _, err := a.engine.StopPromotedWorker(ctx, tx, member, owed[member.Key]); err != nil {
				return err
			}
		}
		a.readTaskAfterCommit(ctx, member.Key)
		return nil
	}
	for _, member := range issues {
		if member.Key != root.Key && member.Tree == root.Tree {
			if err := wake(member, false); err != nil {
				return err
			}
		}
	}
	return wake(root, carriedSlot)
}

type owedArchitectEntry struct {
	Issue record.Issue
	Entry int64
	Row   record.PhaseRow
	Given int64
	Raise bool
}

func retainedWorkerAllowed(issue, root record.Issue, facts record.LineFacts) bool {
	return !facts.NativeTaskIssues[issue.Key] && !facts.StoppedIssues[issue.Key] && !facts.StoppedIssues[root.Key] &&
		record.InWorkflow(issue) && record.InWorkflow(root) && root.HandedOver
}

func agentMissing(c *record.RoleClaim) bool {
	return c == nil || c.State == supervise.StateQueued
}

func (a *Admission) owedEntryRoles(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
) ([]owedArchitectEntry, slotReading, error) {
	read, err := a.readSlotHolders(ctx, tx, issues, slots, facts)
	if err != nil {
		return nil, slotReading{}, err
	}
	owed, err := a.owedOf(ctx, tx, read)
	return owed, read, err
}

type slotReading struct {
	holders    []phaseWorker
	runs       map[claim.Token]record.RoleRun
	architects map[string]record.PhaseEntry
}

func (a *Admission) readSlotHolders(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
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
		architectOnly bool
	}
	var candidates []candidate
	seen := make(map[string]struct{}, len(slots))
	take := func(issue record.Issue) {
		if _, already := seen[issue.Key]; already {
			return
		}
		seen[issue.Key] = struct{}{}
		candidates = append(candidates, candidate{issue: issue})
	}
	for _, slot := range slots {
		if issue, recorded := byKey[slot.Issue]; recorded {
			take(issue)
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
		take(issue)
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
	weighed := make([]string, 0, len(candidates))
	for _, c := range candidates {
		weighed = append(weighed, c.issue.Key)
	}
	if read.architects, err = a.store.ArchitectEntries(ctx, tx, weighed); err != nil {
		return slotReading{}, fmt.Errorf("read the architect entries of %d slot holders: %w", len(weighed), err)
	}
	open, err := a.store.OpenRuns(ctx, tx, weighed)
	if err != nil {
		return slotReading{}, fmt.Errorf("read the open runs of %d slot holders: %w", len(weighed), err)
	}
	var keys []record.RoleRunKey
	hold := func(held phaseWorker) {
		read.holders = append(read.holders, held)
		keys = append(keys, record.RunKey(held.token, held.issue, held.role))
	}
	for _, c := range candidates {
		if !c.architectOnly {
			if root, ok := phaseWorkerRoot(c.issue, byKey, facts); ok &&
				record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
				for _, worker := range a.phaseWorkersOf(project, c.issue, root, open) {
					hold(worker)
				}
			}
		}
		if architect, selected := a.rootArchitectOf(project, c.issue); selected {
			hold(architect)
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

func (a *Admission) owedOf(ctx context.Context, tx pgx.Tx, read slotReading) ([]owedArchitectEntry, error) {
	var owed []owedArchitectEntry
	for _, held := range read.holders {
		if held.role != claim.RoleArchitect {
			continue
		}
		run := read.runs[held.token]
		if !agentMissing(run.Claim) {
			continue
		}
		entry := read.architects[held.issue.Key]
		raise := entry.Entry == 0 && run.Claim != nil
		if !raise && !workflow.OwedEntry(run, held.root, held.role, entry.Entry) {
			continue
		}
		if c := run.Claim; c != nil && c.Pending != nil && c.Pending.StillWorked(held.issue.GenerationOf("start", held.role), held.issue.Phase, c.State) {
			continue
		}
		reached, err := a.architectReached(ctx, tx, held.issue, entry, run)
		if err != nil {
			return nil, err
		}
		if !reached {
			continue
		}
		rows, err := a.store.Phases(ctx, tx, held.issue.Key)
		if err != nil {
			return nil, fmt.Errorf("read the phase rows of %s: %w", held.issue.Key, err)
		}
		owed = append(owed, owedArchitectEntry{
			Issue: held.issue, Entry: entry.Entry, Row: record.ArchitectRow(rows),
			Given: workflow.GivenEntry(run, held.role), Raise: raise,
		})
	}
	return owed, nil
}

type owedWorkerEntry struct {
	worker phaseWorker
	repair workflowcore.StepEntryRepair
}

// owedWorkerEntries returns the entries owed to missing workers, and whether a missing worker was passed over because
// this pass holds no Dispatch plan answer for its issue (currentRetainedEntry reads only a known one).
func (a *Admission) owedWorkerEntries(ctx context.Context, tx pgx.Tx, read slotReading, facts record.LineFacts) ([]owedWorkerEntry, bool, error) {
	var candidates []workflowcore.StepEntryCandidate
	var workers []*phaseWorker
	var tokens []string
	unread := false
	for i := range read.holders {
		held := &read.holders[i]
		run := read.runs[held.token]
		if held.role == claim.RoleArchitect || !agentMissing(run.Claim) || !retainedWorkerAllowed(held.issue, held.root, facts) {
			continue
		}
		if !held.currentRetainedEntry(ctx, run.Claim) {
			if _, found := taskAdmissionReadOf(ctx, held.issue.Key); !found && a.taskAdmission != nil {
				unread = true
			}
			continue
		}
		workers = append(workers, held)
		tokens = append(tokens, string(held.token))
	}
	if len(workers) == 0 {
		return nil, unread, nil
	}
	rows, err := tx.Query(ctx, `select token from claims where token = any($1) and over`, tokens)
	if err != nil {
		return nil, unread, fmt.Errorf("read retired claims for entry repair: %w", err)
	}
	var retired map[string]bool
	var token string
	if _, err := pgx.ForEachRow(rows, []any{&token}, func() error {
		if retired == nil {
			retired = make(map[string]bool)
		}
		retired[token] = true
		return nil
	}); err != nil {
		return nil, unread, fmt.Errorf("read retired claims for entry repair: %w", err)
	}
	workers = slices.DeleteFunc(workers, func(held *phaseWorker) bool { return retired[string(held.token)] })
	for _, held := range workers {
		run := read.runs[held.token]
		checkLoss := workflow.OwedEntry(run, held.root, held.role, held.run.Entry.Entry)
		candidates = append(candidates, workflowcore.StepEntryCandidate{Run: &held.run, CheckLoss: checkLoss})
	}
	repairs, err := workflowcore.StepEntryRepairs(ctx, tx, a.store, a.project, candidates)
	if err != nil {
		return nil, unread, err
	}
	var owed []owedWorkerEntry
	for _, held := range workers {
		run := read.runs[held.token]
		entry := held.run.Entry.Entry
		repair := repairs[held.run.Ref]
		if repair.NoLegacySend {
			continue
		}
		if repair.Ref.Episode != 0 {
			if held.entryCovered(run) {
				continue
			}
		} else {
			if !workflow.OwedEntry(run, held.root, held.role, entry) {
				continue
			}
			if c := run.Claim; c != nil && c.Pending != nil &&
				c.Pending.StillWorked(held.issue.GenerationOf("start", held.role), held.step.Phase, c.State) {
				continue
			}
		}
		owed = append(owed, owedWorkerEntry{worker: *held, repair: repair})
	}
	return owed, unread, nil
}

func (held *phaseWorker) currentRetainedEntry(ctx context.Context, c *record.RoleClaim) bool {
	local := held.issue
	run := held.run
	if run.Mark != record.RunOpen || run.Ref.Generation() != local.Generation || run.Entry.Entry <= 0 ||
		run.Kept.Report != nil && *run.Kept.Report != "" {
		return false
	}
	read, known := knownTaskAdmission(ctx, local)
	if !known || read.err != nil || read.entryPlan == nil || read.entryPlan.Generation != int64(local.Generation) ||
		claim.IsTreeRoot(local.Key, local.Tree) && !read.canResumeInSlot ||
		read.boundParent != "" && read.boundParent != intake.ParentKey(local.Parent) ||
		!slices.ContainsFunc(read.entryPlan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == run.Ref.Task().String() }) {
		return false
	}
	if (read.entryPlan.Version == nil && run.PlanVersion != 0 ||
		read.entryPlan.Version != nil && *read.entryPlan.Version != run.PlanVersion) ||
		(read.entryPlan.ArtifactID == nil && run.PlanArtifact != "" ||
			read.entryPlan.ArtifactID != nil && *read.entryPlan.ArtifactID != run.PlanArtifact) {
		return false
	}
	return run.Wait == nil || run.Wait.EndedAt != nil || c == nil || run.Wait.Session != c.Session
}

func (held *phaseWorker) entryCovered(run record.RoleRun) bool {
	entry := held.run.Entry.Entry
	given := workflow.GivenEntry(run, held.role)
	c := run.Claim
	if given > entry {
		return true
	}
	task, branch := held.run.Ref.Task().String(), held.run.Branch
	matchesWork := func(gotTask, gotBranch string) bool {
		return (gotTask == task || gotTask == "" && task == "default") &&
			cmp.Or(gotBranch, claim.IssueBranch(held.issue.Key)) == branch
	}
	generation := held.issue.GenerationOf("start", held.role)
	if c != nil && c.Pending != nil && c.PendingHasText && c.Tree == held.root.Key {
		p := c.Pending
		if p.StillWorked(generation, held.deliveryPhase, c.State) && cmp.Or(p.Role, c.Role) == held.role &&
			(p.Entry == entry || p.PhaseAssignment && p.PhaseAssignmentEntry == entry) && matchesWork(p.PlanTask, p.Branch) {
			return true
		}
	}
	stop := workflow.ActingStop(run, held.root)
	for _, queued := range run.Queued {
		q := queued.Request
		if workflow.StartActs(queued, stop, held.deliveryPhase) && q.Role == held.role && q.Tree == held.root.Key &&
			q.Generation == generation && q.Entry == entry && q.Task != "" && matchesWork(q.PlanTask, q.Branch) &&
			(queued.Running || given < entry || q.ResendEntry) {
			return true
		}
	}
	return false
}

func (a *Admission) resumeRetainedEntries(ctx context.Context, tx pgx.Tx, candidates slotReading, facts record.LineFacts) (bool, error) {
	owed, unread, err := a.owedWorkerEntries(ctx, tx, candidates, facts)
	if err != nil {
		return unread, err
	}
	for _, entry := range owed {
		held, repair := entry.worker, entry.repair
		if repair.Ref.Episode != 0 {
			if err := a.engine.SendOwedEntryOfStep(ctx, tx, held.issue, held.step, held.run, repair.Ref,
				held.run.Ref.Generation(), repair.Fresh, repair.Reason); err != nil {
				return unread, fmt.Errorf("resend the worker entry of slotted issue %s: %w", held.issue.Key, err)
			}
			pg.OnCommit(ctx, func() {
				a.log.Warn("admission: sent the work of an open step obligation again", "issue", held.issue.Key,
					"role", held.role, "entry", held.run.Entry.Entry, "obligation", repair.Ref.Subject, "episode", repair.Ref.Episode)
			})
			continue
		}
		scope, err := a.engine.ScopeOfStep(ctx, tx, held.issue, held.step)
		if err != nil {
			return unread, err
		}
		if err := a.engine.SendOwedEntry(ctx, tx, scope, held.role, held.run); err != nil {
			return unread, fmt.Errorf("start the worker of slotted issue %s again: %w", held.issue.Key, err)
		}
	}
	return unread, nil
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

func (a *Admission) resumeSlottedEntries(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
) (bool, error) {
	owed, read, err := a.owedEntryRoles(ctx, tx, issues, slots, facts)
	if err != nil {
		return false, err
	}
	for _, start := range owed {
		if start.Raise {
			if err := a.engine.StartArchitect(ctx, tx, start.Issue); err != nil {
				return false, fmt.Errorf("raise the phase entry of the architect of slotted root %s: %w", start.Issue.Key, err)
			}
			pg.OnCommit(ctx, func() {
				a.log.Warn("admission: a root architect's phases row named no entry, so the pass raised one and sent its work",
					"issue", start.Issue.Key, "role", claim.RoleArchitect, "phase", start.Issue.Phase, "given", start.Given)
			})
			continue
		}
		if err := a.engine.SendArchitectStart(ctx, tx, start.Issue, start.Row); err != nil {
			return false, fmt.Errorf("start the architect of slotted root %s again: %w", start.Issue.Key, err)
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: a role was behind the entry it stands on, so that entry's work is sent again",
				"issue", start.Issue.Key, "role", claim.RoleArchitect, "phase", start.Issue.Phase, "entry", start.Entry, "given", start.Given)
		})
	}
	return a.resumeRetainedEntries(ctx, tx, read, facts)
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
	var moved []record.OwedStart
	tokens := make([]claim.Token, 0, len(facts.OwedRows))
	for _, owed := range facts.OwedRows {
		issue, recorded := byKey[owed.Issue]
		root, rooted := byKey[issue.Tree]
		runs := recorded && rooted && !record.OutOfWorkflow(issue.Status) && !root.Lingers() && owed.Generation == issue.Generation
		if runs && owed.Stands {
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
	if len(moved) == 0 {
		return finished, nil
	}
	held, err := a.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return finished, err
	}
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
	return finished, nil
}

const strandedChildRereadLine = "admission: a tree's return re-enters no stranded child on the move its record stored; the issue reconcile reads its Dispatch event log for the move that opened its current todo"

// rereadStrandedChildren re-enters no child the tree left at done with status todo on the move its
// record holds: the child can have left todo and come back in events the daemon missed, and only its
// Dispatch event log tells. Its issue reconcile reads that log, and the listing re-enters a child
// whose record proves no move (TodoMoveSeq 0) on the move the log proves.
func (a *Admission) rereadStrandedChildren(ctx context.Context, tx pgx.Tx, candidate record.Issue, issues []record.Issue) error {
	for _, child := range issues {
		if child.Key == candidate.Key || child.Tree != candidate.Tree {
			continue
		}
		if child.Status != "todo" || child.Phase != phase.Done || child.StoppedBy != "" {
			continue
		}
		if err := a.store.ForgetTodoMove(ctx, tx, child.Key); err != nil {
			return fmt.Errorf("leave stranded child %s to its issue reconcile: %w", child.Key, err)
		}
		a.logOnCommit(ctx, strandedChildRereadLine, "issue", child.Key, "tree", candidate.Tree, "recorded", child.LastDispatchSeq, "stored", child.TodoMoveSeq)
		a.engine.RereadOnCommit(ctx, child.Key)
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
