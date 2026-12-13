package supervise

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// RelaunchView is one coherent store read of a claim's committed allowance and its durable
// relaunch attempt, for the keeper and the pod round, which must not rely on a sweep snapshot.
type RelaunchView struct {
	Claim                  Claim
	LastRelaunch           time.Time
	LastRelaunchGeneration uint64
	Attempt                *RelaunchAttempt
}

// RelaunchView reads the claim afresh from the store.
func (m *Machine) RelaunchView(ctx context.Context) (RelaunchView, error) {
	c, found, err := m.deps.Store.ReadClaim(ctx, m.View().Token)
	if err != nil {
		return RelaunchView{}, err
	}
	if !found {
		return RelaunchView{}, errors.New("the claim of the relaunch view no longer exists")
	}
	return RelaunchView{Claim: c, LastRelaunch: c.LastRelaunch, LastRelaunchGeneration: c.LastRelaunchGeneration, Attempt: c.RelaunchAttempt}, nil
}

// reachEndCommit is the Ended settlement the decision's next claim write commits in place of
// that write, so the claim state the existing end path computes commits with the attempt.
type reachEndCommit struct {
	expected    RelaunchStanding
	observation runtime.Observation
	held        HeldEnding
	continuing  bool
}

func (m *Machine) pendingReach() bool {
	return m.claim.RelaunchAttempt != nil && m.claim.RelaunchAttempt.Pending()
}

func (m *Machine) dispatchingReach() bool {
	return m.claim.RelaunchAttempt != nil && m.claim.RelaunchAttempt.Phase == RelaunchDispatching
}

func (m *Machine) continuingReach() bool {
	return m.claim.RelaunchAttempt != nil && m.claim.RelaunchAttempt.OwnsContinuation()
}

func (m *Machine) acceptAttempt(w AttemptWrite) {
	a := w.Attempt.Clone()
	m.claim.RelaunchAttempt = &a
	if w.Claim != nil {
		m.claim.LastRelaunch, m.claim.LastRelaunchGeneration = w.Claim.LastRelaunch, w.Claim.LastRelaunchGeneration
	}
}

// attemptSettled ends a decision whose attempt the store had already moved past: the machine is
// built again over the settled row, as a refused write's is, with no refused-write line or notice.
func (m *Machine) attemptSettled(method string, w AttemptWrite) error {
	m.log.Info("supervise: the relaunch attempt had already settled; the claim is read again and the request is decided against it",
		"method", method, "attempt", w.Attempt.ID, "disposition", string(w.Disposition))
	err := fmt.Errorf("%s: the relaunch attempt had already settled: %w", method, ErrRelaunchPending)
	if m.refusal == nil {
		m.refusal = &claimRefusal{store: method, err: err}
	}
	return err
}

// saveReachHold writes a change of the held suspension, pause or retirement before memory takes it.
func (m *Machine) saveReachHold(ctx context.Context, ending HeldEnding) error {
	if !m.dispatchingReach() {
		return nil
	}
	w, err := m.deps.Store.HoldRelaunchEnding(ctx, m.claim.Token, m.claim.RelaunchAttempt.ID, ending)
	if err != nil {
		return err
	}
	if !w.Confirmed() {
		return m.attemptSettled("HoldRelaunchEnding", w)
	}
	m.acceptAttempt(w)
	return nil
}

func (m *Machine) restoreReachHold() {
	m.reachEnding, m.reachReservation = nil, nil
	if !m.dispatchingReach() {
		return
	}
	request, held := m.claim.RelaunchAttempt.Held.Suspension()
	if !held {
		return
	}
	request.Claim = m.claim.Token
	if request.By.Holds() {
		request.Deadline = m.deps.Clock.Now().Add(m.deps.Timeouts.Stop)
		m.armAt(TimerSuspend, request.Deadline, "")
	}
	m.held = &request
}

func (m *Machine) checkedReachClaim(ctx context.Context, step StepRecord) (Claim, error) {
	checked := m.claim
	checked.Step = step
	checked.ActivityAt, checked.ActivityBackground, checked.ActivityKinds = time.Time{}, false, nil
	if m.deps.ClaimActivity != nil {
		report, found, err := m.deps.ClaimActivity(ctx, m.claim.Token, m.claim.Generation)
		if err != nil {
			return Claim{}, err
		}
		if found {
			checked.ActivityAt, checked.ActivityBackground, checked.ActivityKinds = report.At, report.Background, report.Kinds
		}
	}
	return checked, nil
}

// incumbentBackend is the backend the running process was actually launched on, and the zero
// value where provenance does not name this process.
func (m *Machine) incumbentBackend() runtime.Backend {
	if m.claim.ProcessBackend.Matches(m.claim) {
		return m.claim.ProcessBackend.Backend
	}
	return ""
}

func (m *Machine) relaunchUnreachable(ctx context.Context, request RequestRelaunch) error {
	refuse := func(err error) error {
		return &RefusedError{State: m.claim.State, Request: "relaunch", Reason: err.Error(), Err: err}
	}
	if m.pendingReach() || m.continuingReach() {
		return m.reconcileRelaunch(ctx)
	}
	switch {
	case m.held != nil && m.held.By == SuspendedByOperator:
		return refuse(ErrOperatorSuspensionHeld)
	case m.held != nil:
		return refuse(errors.New("a suspension is held over the claim"))
	case m.wake != nil:
		return refuse(errors.New("a launch of the claim waits its turn"))
	case m.compacting != nil:
		return refuse(errors.New("the claim's session is being compacted"))
	case m.claim.Locator == nil:
		return refuse(errors.New("the claim records no process"))
	case m.claim.Gone():
		return refuse(errors.New("the claim has ended"))
	}
	checked, err := m.checkedReachClaim(ctx, request.Step)
	if err != nil {
		return refuse(err)
	}
	if why := EvaluateRelaunchGuard(checked, m.steppedAt, m.deps.Clock.Now(), m.deps.TurnActivityHeartbeatContract); why != "" {
		return refuse(fmt.Errorf("%w: %s", ErrRelaunchGuard, why))
	}
	backend, supported := m.deps.Runtime.(runtime.InPlaceRelauncher)
	if !supported {
		return refuse(errors.New("the runtime cannot hold a same-session stop"))
	}
	id := rand.Text()
	plan, err := backend.PrepareRelaunchStop(ctx, *m.claim.Locator, m.claim.Role, m.claim.Generation, m.incumbentBackend(), request.MayReplacePod, id)
	if err != nil {
		return refuse(err)
	}
	if err := m.checkLaunch(ctx); err != nil {
		if treelifecycle.Refuses(err) {
			return refuse(fmt.Errorf("%w: %w", ErrTreeRefusesLaunch, err))
		}
		return refuse(fmt.Errorf("%w: %w", ErrTreeCheckFailed, err))
	}
	at := request.At
	if at.IsZero() {
		at = m.deps.Clock.Now()
	}
	a, err := NewRelaunchAttempt(id, m.claim, plan, request.Cause, at)
	if err != nil {
		return refuse(err)
	}
	w, err := m.deps.Store.BeginRelaunchAttempt(ctx, m.claim, a)
	if err != nil {
		read, found, readErr := m.deps.Store.ReadRelaunchAttempt(context.WithoutCancel(ctx), m.claim.Token)
		if readErr != nil || !found || read.ID != id {
			return refuse(fmt.Errorf("the relaunch was not recorded, so nothing was stopped: %w", errors.Join(err, readErr)))
		}
		w = AttemptWrite{Disposition: AttemptAlreadyApplied, Attempt: read}
	}
	if w.Disposition == AttemptMissing {
		return refuse(errors.New("the claim of the relaunch is gone"))
	}
	m.acceptAttempt(w)
	m.log.Warn("supervise: relaunching a claim Envoy cannot reach on its same session; the stop charges nothing",
		"attempt", w.Attempt.ID, "incarnation", w.Attempt.Target.Incarnation, "cause", w.Attempt.Cause)
	return m.reconcileRelaunch(ctx)
}

// ReconcileRelaunch is the boot's and the minute sweep's same decision over a durable attempt.
func (m *Machine) ReconcileRelaunch(ctx context.Context) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReconcileRelaunch"
	if err := m.rereadWait(); err != nil {
		return err
	}
	m.repair(ctx)
	if m.refusal != nil {
		return m.refusal.err
	}
	if err := m.dropEndedPauseHold(ctx); err != nil {
		return err
	}
	err := m.reconcileRelaunch(ctx)
	if m.refusal == nil {
		err = errors.Join(err, m.settle(ctx))
	}
	return err
}

func (m *Machine) reachMaySend(ctx context.Context, a *RelaunchAttempt) (bool, string, error) {
	if _, retiring := a.Held.Retirement(); retiring {
		return true, "", nil
	}
	if m.held != nil {
		due := !m.held.Deadline.IsZero() && !m.deps.Clock.Now().Before(m.held.Deadline)
		return !m.turnOpen() || due, "", nil
	}
	step := m.claim.Step
	read, found, err := m.deps.Store.ReadClaim(ctx, m.claim.Token)
	if err != nil {
		return false, "", err
	}
	if found {
		step = read.Step
	}
	checked, err := m.checkedReachClaim(ctx, step)
	if err != nil {
		return false, "", err
	}
	why := EvaluateRelaunchGuard(checked, m.steppedAt, m.deps.Clock.Now(), m.deps.TurnActivityHeartbeatContract)
	if _, paused := m.pauseHolds(); paused && why == "" && !m.claim.Token.IsController() {
		why = "the project is paused"
	}
	return why == "" && m.compacting == nil, why, nil
}

func (m *Machine) reconcileRelaunch(ctx context.Context) error {
	if m.continuingReach() {
		if m.claim.State == StateLaunchUncertain || m.claim.Gone() || m.claim.Locator != nil || m.wake != nil || m.relaunch != nil {
			return nil
		}
		return m.launchAfter(ctx, false, !m.claim.Token.IsController(), false, nil, noEnd)
	}
	if !m.pendingReach() {
		return nil
	}
	a := m.claim.RelaunchAttempt
	if a.Evidence != nil && endedObservation(*a.Evidence) {
		return m.finishReachEnd(ctx, *a.Evidence)
	}
	backend, supported := m.deps.Runtime.(runtime.InPlaceRelauncher)
	if !supported {
		return ErrRelaunchPending
	}
	maySend, why, err := m.reachMaySend(ctx, a)
	if err != nil {
		return err
	}
	if a.Phase == RelaunchPrepared && !maySend {
		refusal := RefusedRelaunch{Proof: RelaunchRefusal{Prepared: true, Reason: "nothing was sent: " + why}, At: m.deps.Clock.Now()}
		w, err := ConfirmRelaunchSettlement(ctx, m.deps.Store, m.claim.Token, a.ID, refusal)
		if err != nil {
			return err
		}
		if !w.Confirmed() {
			return m.attemptSettled("SettleRelaunchAttempt", w)
		}
		m.acceptAttempt(w)
		return &RefusedError{State: m.claim.State, Request: "relaunch", Reason: why, Err: ErrRelaunchGuard}
	}
	if maySend {
		if err := m.dispatchReach(ctx, a.Plan); err != nil {
			return err
		}
	}
	finding, stopErr := backend.ContinueRelaunchStop(ctx, m.claim.RelaunchAttempt.Plan, maySend)
	if finding.Kind == runtime.RelaunchStopNeedsPodSuspension && maySend && finding.NextPlan != nil {
		if err := m.dispatchReach(ctx, *finding.NextPlan); err != nil {
			return err
		}
		finding, stopErr = backend.ContinueRelaunchStop(ctx, m.claim.RelaunchAttempt.Plan, true)
	}
	switch finding.Kind {
	case runtime.RelaunchStopEnded:
		return m.recordReachEnd(ctx, finding.Observation)
	case runtime.RelaunchStopNotSent:
		if finding.NoSend == nil {
			break
		}
		refusal := RefusedRelaunch{Proof: RelaunchRefusal{NoSend: finding.NoSend, Reason: finding.NoSend.Reason}, At: m.deps.Clock.Now()}
		w, err := ConfirmRelaunchSettlement(context.WithoutCancel(ctx), m.deps.Store, m.claim.Token, a.ID, refusal)
		if err != nil {
			return err
		}
		if w.Confirmed() {
			m.acceptAttempt(w)
			return &RefusedError{State: m.claim.State, Request: "relaunch", Reason: finding.NoSend.Reason, Err: stopErr}
		}
	case runtime.RelaunchStopOutlived:
		m.log.Error("supervise: the original process outlived the relaunch's stop; the attempt stays pending",
			"attempt", a.ID, "incarnation", a.Target.Incarnation, "error", stopErr)
		return errors.Join(ErrRelaunchPending, runtime.ErrProcessOutlivedStop, stopErr)
	}
	return errors.Join(ErrRelaunchPending, stopErr)
}

func (m *Machine) dispatchReach(ctx context.Context, plan runtime.RelaunchStopPlan) error {
	a := m.claim.RelaunchAttempt
	nonce := rand.Text()
	w, err := m.deps.Store.DispatchRelaunchAttempt(ctx, m.claim.Token, a.ID, nonce, plan)
	if err != nil {
		read, found, readErr := m.deps.Store.ReadRelaunchAttempt(context.WithoutCancel(ctx), m.claim.Token)
		if readErr != nil || !found || read.ID != a.ID || read.DispatchID != nonce {
			return errors.Join(err, readErr)
		}
		w = AttemptWrite{Disposition: AttemptAlreadyApplied, Attempt: read}
	}
	if !w.Confirmed() {
		return m.attemptSettled("DispatchRelaunchAttempt", w)
	}
	m.acceptAttempt(w)
	return nil
}

func (m *Machine) recordReachEnd(ctx context.Context, observation runtime.Observation) error {
	w, err := m.deps.Store.RecordRelaunchEvidence(context.WithoutCancel(ctx), m.claim.Token, m.claim.RelaunchAttempt.ID, observation)
	if err != nil {
		return err
	}
	if !w.Confirmed() {
		return m.attemptSettled("RecordRelaunchEvidence", w)
	}
	m.acceptAttempt(w)
	return m.finishReachEnd(ctx, *m.claim.RelaunchAttempt.Evidence)
}

// finishReachEnd runs the existing claim transition for the original target's end; its first
// claim write commits as the attempt's Ended settlement (attemptMachineStore).
func (m *Machine) finishReachEnd(ctx context.Context, observation runtime.Observation) error {
	a := m.claim.RelaunchAttempt
	if !a.Pending() {
		return nil
	}
	held := a.Held
	if _, retiring := held.Retirement(); !retiring {
		held = HeldEnding{}
		if m.held != nil {
			held = SuspendingRelaunch(*m.held)
		}
	}
	continuing := a.Phase == RelaunchDispatching && !a.IndependentEnd(observation)
	m.reachEnding = &reachEndCommit{expected: RelaunchStandingOf(m.claim), observation: observation, held: held, continuing: continuing}
	if cause, retiring := held.Retirement(); retiring {
		if !continuing {
			m.chargeReachIndependentEnd(ctx, observation)
		}
		return m.retire(ctx, cause, releaseOwed)
	}
	if request, suspending := held.Suspension(); suspending {
		request.Claim = m.claim.Token
		if request.Pause == 0 {
			if !continuing {
				m.chargeReachIndependentEnd(ctx, observation)
			}
			return m.suspendedFor(ctx, request, true, stopMade)
		}
		m.takeBackReach(observation.OutOfMemory)
		m.awaitRecord(m.letGo(ctx, a.Cause))
		m.claim.State = StateLaunching
		if err := m.persist(ctx); err != nil {
			return err
		}
		return m.suspendedFor(ctx, request, true, stopMade)
	}
	if !continuing {
		return m.died(ctx, observation)
	}
	m.takeBackReach(observation.OutOfMemory)
	m.awaitRecord(m.letGo(ctx, a.Cause))
	m.claim.State = StateLaunching
	if err := m.persist(ctx); err != nil {
		return err
	}
	if !m.continuingReach() {
		return nil
	}
	return m.launchAfter(ctx, false, !m.claim.Token.IsController(), false, nil, noEnd)
}

// takeBackReach takes the cut turn's task back in memory; the Ended settlement writes it with the
// claim, so no transaction can leave the task confirmed beside a claim with no process.
func (m *Machine) takeBackReach(outOfMemory bool) {
	p := m.claim.Pending
	if p == nil || p.ConfirmedAt.IsZero() {
		return
	}
	m.untellInFlight()
	if m.confirmationInDoubt() {
		m.claim.Handshake, _ = m.claim.Handshake.unconfirmed(*p)
	}
	p.ID, p.ConfirmedAt, p.Interrupted, p.OutOfMemory = rotateTaskID(p.ID), time.Time{}, true, outOfMemory
	p.credit(nil)
	m.cutTurnOf = p.ID
	m.unsaved = true
	m.carryTakeBack(true)
	m.forgetOutstanding()
	m.clearRestoredDoubt()
}

// chargeReachIndependentEnd applies died's accounting to an original-target end with its own
// cause, which the free ambiguity rule never covers.
func (m *Machine) chargeReachIndependentEnd(ctx context.Context, observation runtime.Observation) {
	m.claim.LastDeathCause, m.claim.LastDeathAt = deathCause(observation), m.deps.Clock.Now()
	m.claim.PodEnd = observation.PodEnd
	m.recordGoneEnd(ctx, endDied(observation), observation.Cause.Kind, false, false, true)
	m.takeBackReach(observation.OutOfMemory)
	if m.claim.DeathCharged {
		return
	}
	o := m.endOutcome(runtime.OutcomeProcessDied, "died")
	m.claim.DeathCharged = true
	if Charges(o) {
		m.sessionEnded(diedEnding(slices.Contains(unready, m.claim.State), m.claim.LastDeathCause))
	}
	m.chargeDeath(o)
}

// writeReachEnd commits the Ended settlement, and reports whether the store applied it now; a
// settlement it had applied already leaves the caller's own write to be made as it was.
func (m *Machine) writeReachEnd(ctx context.Context, next Claim, delivery *Delivery, retire string) (bool, error) {
	ending, a := m.reachEnding, m.claim.RelaunchAttempt
	proposal := EndedRelaunch{Expected: ending.expected, Observation: ending.observation, Next: next,
		Delivery: delivery, RetireDelivery: retire, Held: ending.held, Continue: ending.continuing, At: m.deps.Clock.Now()}
	w, err := ConfirmRelaunchSettlement(ctx, m.deps.Store, m.claim.Token, a.ID, proposal)
	if err != nil {
		return false, err
	}
	if !w.Confirmed() {
		return false, m.attemptSettled("SettleRelaunchAttempt", w)
	}
	m.acceptAttempt(w)
	m.reachEnding = nil
	return w.Disposition == AttemptApplied, nil
}

func (m *Machine) writeReachReservation(ctx context.Context, next Claim) error {
	reserved := ReservedRelaunch{Expected: *m.reachReservation, Next: next, Generation: next.Generation, At: m.deps.Clock.Now()}
	w, err := ConfirmRelaunchSettlement(ctx, m.deps.Store, m.claim.Token, m.claim.RelaunchAttempt.ID, reserved)
	if err != nil {
		return err
	}
	if !w.Confirmed() {
		return m.attemptSettled("SettleRelaunchAttempt", w)
	}
	m.acceptAttempt(w)
	return nil
}

// acceptReachSuccess fences the successful locator write of a reserved continuation; a process
// whose reservation the store no longer holds is stopped before any write records it.
func (m *Machine) acceptReachSuccess(ctx context.Context, loc runtime.Locator) error {
	if !m.continuingReach() {
		return nil
	}
	a := m.claim.RelaunchAttempt
	if a.Continuation.State != ContinuationReserved || a.Continuation.Generation != m.claim.Generation {
		return errors.Join(ErrRelaunchPending, m.deps.Runtime.Suspend(context.WithoutCancel(ctx), loc))
	}
	m.claim.ContinuedFence = &ContinuedFence{AttemptID: a.ID, ReservationGeneration: m.claim.Generation,
		SuccessorGeneration: m.claim.Generation, SuccessorIncarnation: loc.Incarnation}
	return nil
}

// ConfirmRelaunchSettlement resolves an unknown commit by reading the attempt's identity and
// asking again, which the store answers AlreadyApplied with the stored claim.
func ConfirmRelaunchSettlement(ctx context.Context, store Store, token claim.Token, id string, settlement RelaunchSettlement) (AttemptWrite, error) {
	w, err := store.SettleRelaunchAttempt(ctx, token, id, settlement)
	if err == nil {
		return w, nil
	}
	a, found, readErr := store.ReadRelaunchAttempt(context.WithoutCancel(ctx), token)
	if readErr != nil || !found || a.ID != id || !a.MatchesSettlement(settlement) {
		return w, errors.Join(err, readErr)
	}
	return store.SettleRelaunchAttempt(context.WithoutCancel(ctx), token, id, settlement)
}

// attemptMachineStore keeps each caller's own transaction for its claim write, carrying the
// successor fence, and substitutes only the attempt's Ended settlement and pre-runtime
// reservation, which must commit the claim in the attempt's own transaction.
type attemptMachineStore struct {
	Store
	machine *Machine
}

func (s attemptMachineStore) written(c Claim, err error) error {
	if err != nil {
		return err
	}
	m := s.machine
	if a := m.claim.RelaunchAttempt; a != nil {
		next, err := a.AfterClaimWrite(c)
		if err != nil {
			return err
		}
		m.claim.RelaunchAttempt = &next
	}
	if f := c.ContinuedFence; f != nil && m.claim.ContinuedFence != nil && *f == *m.claim.ContinuedFence {
		m.claim.ContinuedFence = nil
	}
	return nil
}

func (s attemptMachineStore) PutClaim(ctx context.Context, c Claim) error {
	if s.machine.reachEnding != nil {
		if applied, err := s.machine.writeReachEnd(ctx, c, nil, ""); applied || err != nil {
			return err
		}
	}
	if s.machine.reachReservation != nil {
		return s.machine.writeReachReservation(ctx, c)
	}
	return s.written(c, s.Store.PutClaim(ctx, c))
}

func (s attemptMachineStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	if s.machine.reachEnding != nil {
		if applied, err := s.machine.writeReachEnd(ctx, c, &d, ""); applied || err != nil {
			return err
		}
	}
	if s.machine.reachReservation != nil {
		return &RowRefusedError{Rule: RuleRelaunchFence, Err: errors.New("a launch reservation carries no task take-back")}
	}
	return s.written(c, s.Store.PutClaimAndDelivery(ctx, c, d))
}

func (s attemptMachineStore) RetireDelivery(ctx context.Context, c Claim, id string) error {
	if s.machine.reachEnding != nil {
		if applied, err := s.machine.writeReachEnd(ctx, c, nil, id); applied || err != nil {
			return err
		}
	}
	return s.written(c, s.Store.RetireDelivery(ctx, c, id))
}

func (s attemptMachineStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	bound, err := s.Store.AdmitClaim(ctx, c)
	if err == nil {
		err = s.written(bound, nil)
	}
	return bound, err
}

func (s attemptMachineStore) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, error) {
	freed, err := s.Store.ReleaseHolds(ctx, c, holds)
	if err == nil {
		err = s.written(c, nil)
	}
	return freed, err
}

func (m *Machine) resumeProcess(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	m.launchedProcessBackend = runtime.Of(spec.Backend)
	return m.deps.Runtime.Resume(ctx, previous, spec)
}

func relaunchClaim(m *Machine, ctx context.Context, event Event) error {
	return m.relaunchUnreachable(ctx, event.(RequestRelaunch))
}
