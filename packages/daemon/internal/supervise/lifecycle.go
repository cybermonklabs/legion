package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type StartObligation struct {
	Project    string `json:"project,omitempty"`
	Issue      string `json:"issue,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Episode    int64  `json:"episode,omitempty"`
}

func (o StartObligation) Valid() bool {
	return strings.TrimSpace(o.Project) != "" && strings.TrimSpace(o.Issue) != "" &&
		o.Generation > 0 && o.Generation <= uint64(1<<63-1) &&
		strings.TrimSpace(o.Kind) != "" && strings.TrimSpace(o.Subject) != "" && o.Episode > 0
}

type StartWork struct {
	Phase      phase.Phase
	Generation uint64
	PlanTask   string
	Agent      plan.AgentID
	Obligation StartObligation
}

func (start StartWork) kept() StartWork {
	start.Agent = ""
	return start
}

var ErrStartLeft = errors.New("this start's step no longer stands: its run ended, its task is held, or its phase or generation changed")

func (m *Machine) startHolds(ctx context.Context, start StartWork) error {
	holds, err := m.stepStands(ctx, Delivery{Phase: start.Phase, Generation: start.Generation, PlanTask: start.PlanTask})
	if err != nil {
		return err
	}
	if !holds {
		return fmt.Errorf("start of %s for phase %s of run %d: %w", m.claim.Token, start.Phase, start.Generation, ErrStartLeft)
	}
	return nil
}

type reviveSession struct {
	replacementReason string
	newCodexHome      bool
	// liftsStop lifts the claim's stop mark (Machine.liftStop) once the admission is written: an asked retry,
	// an asked fresh session or an exempt spawn is a start written after the stop.
	liftsStop      bool
	retryAdmission bool
}

func (m *Machine) revive(ctx context.Context, request string, exempt, requested bool, place *wakepace.Place, start StartWork, session reviveSession, admitted func()) error {
	another := m.claim.SessionOfAnotherAgent(start.Agent)
	leave := another || session.replacementReason != ""
	var epoch uint64
	if leave {
		var err error
		if epoch, err = m.mayForget(ctx, request); err != nil {
			return err
		}
	}
	if until, waits := m.writesWait(); waits {
		m.log.Info("supervise: the launch waits out the window after a refused claim write; it is made at the window's end",
			"request", request, "state", m.claim.State, "writesWaitUntil", until)
		m.reviveAfterWindow(until, request, exempt, requested, start, session, admitted)
		return nil
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	c.Start = start.kept()
	held := m.claim.SessionAgent
	var abandoned AbandonedSession
	if leave {
		why := session.replacementReason
		if another {
			why = fmt.Sprintf("the step it was started for is another agent's (%s) than the one whose session it held (%s)",
				start.Agent, held)
		}
		abandoned = m.abandonedSession(why)
	}
	if start.Agent != "" {
		c.SessionAgent = start.Agent
	}
	if leave {
		forgetStored(&c, abandoned)
		c.ClearedAtEpoch = epoch
	}
	if session.newCodexHome || another {
		c.authorizeFreshCodexLaunch()
	}
	if err := m.admitClaim(ctx, request, c, session.retryAdmission || m.claim.BootRelaunchOwed); err != nil {
		return err
	}
	m.claim.Start = start.kept()
	if another {
		m.log.Info("supervise: the step this start is for is another agent's than the one whose session the claim holds, so it starts in a new session",
			"request", request, "agent", start.Agent, "sessionAgent", held, "session", m.claim.Session)
		m.lostCause = ""
	}
	if leave {
		m.forget(abandoned)
	}
	m.claim.SessionRun.CodexFreshGeneration = c.SessionRun.CodexFreshGeneration
	m.claim.SessionRun.CodexHomeGeneration = c.SessionRun.CodexHomeGeneration
	if start.Agent != "" {
		m.claim.SessionAgent = start.Agent
	}
	if session.liftsStop {
		if err := m.liftStop(ctx); err != nil {
			return err
		}
	}
	if admitted != nil {
		admitted()
	}
	return m.launchAfter(ctx, false, exempt, requested, place, noEnd)
}

func (c Claim) SessionOfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(c.SessionAgent, agent)
}

func otherAgent(held, agent plan.AgentID) bool {
	return agent != "" && held != "" && held != agent
}

func (m *Machine) reviveAfterWindow(until time.Time, request string, exempt, requested bool, start StartWork, session reviveSession, admitted func()) {
	found := m.claim.State
	session.retryAdmission = true
	m.relaunchLater(until.Sub(m.deps.Clock.Now()), WakeLaunch, func(ctx context.Context) error {
		m.claim.State = found
		switch err := m.startHolds(ctx, start); {
		case errors.Is(err, ErrStartLeft):
			m.log.Info("supervise: the start whose launch waited out the window is of work its issue has left; the claim stays as the request found it, with no process started",
				"state", found, "error", err)
			return nil
		case err != nil:
			m.log.Warn("supervise: the read of the work of the start whose launch waited out the window failed; it is read again at the probe interval",
				"state", found, "error", err)
			m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, session, admitted)
			return nil
		}
		err := m.revive(ctx, request, exempt, requested, nil, start, session, admitted)
		if errors.Is(err, ErrRetryOwedRelaunch) {
			m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, session, admitted)
		}
		return err
	})
	m.relaunch.beforeAdmission = found
}

var errSpawnAdmissionWaiting = wait.Errorf("the claim's launch is waiting for admission")

func (m *Machine) spawnWaitsForAdmission() bool {
	return m.relaunch != nil && m.relaunch.beforeAdmission != ""
}

// SpawnAdmissionWait tells a durable start caller whether an apparent launch is still awaiting admission.
func (m *Machine) SpawnAdmissionWait() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claim.State == StateQueued || m.spawnWaitsForAdmission() {
		return wait.Routine(errSpawnAdmissionWaiting)
	}
	return nil
}

// checkLaunch checks a launch with its tree's lifecycle (Store.CheckLaunch). That check refuses a claim the
// lifecycle never bound. So an exact task claim that it never bound (a task-only process, whose claim the task roster
// admitted itself) is first admitted to it (bindToTree), on every launch path: a prompt retirement, a death, a
// stale-plugin relaunch or a start the machine makes. A lifecycle that refuses the admission (its tree's cleanup
// reserved, say) refuses the launch as the check refuses a bound claim's.
func (m *Machine) checkLaunch(ctx context.Context) error {
	if m.claim.unboundToTree() && m.deps.TaskClaim != nil {
		exact, err := m.deps.TaskClaim(ctx, m.claim.Token)
		if err != nil {
			return err
		}
		if exact {
			if err := m.bindToTree(ctx); err != nil {
				return err
			}
		}
	}
	return m.deps.Store.CheckLaunch(ctx, m.claim)
}

func (m *Machine) relaunchRefused(ctx context.Context, kind WakeKind, relaunch func(context.Context) error, err error) error {
	if errors.Is(err, ErrStartStopped) {
		return err
	}
	if m.claim.Locator != nil || !slices.Contains(live, m.claim.State) {
		if (errors.Is(err, treelifecycle.ErrCleanupReserved) || errors.Is(err, treelifecycle.ErrEpochStale) ||
			errors.Is(err, treelifecycle.ErrLifecycleClosed) || errors.Is(err, treelifecycle.ErrLifecycleAbsent)) && m.spendStart() {
			return errors.Join(err, m.persistSpentStart(ctx))
		}
		return err
	}
	if errors.Is(err, treelifecycle.ErrCleanupReserved) {
		m.log.Warn("supervise: the tree's cleanup is reserved and the retired process is stopped; ending the claim's session for the tree's close", "error", err)
		m.askEnd(daemonAsked("close", "the tree's cleanup is reserved"))
		return errors.Join(err, m.ended(ctx, daemonEnd, stopOwed))
	}
	if !wait.OnlyRoutine(err) {
		m.launchCheckWaiting = false
		m.log.Warn(relaunchRefusedLine, "error", err)
		return m.retryLaunchAtProbe(ctx, kind, relaunch, err)
	}
	m.relaunchLater(m.deps.Timeouts.Probe, kind, m.retryHolding(m.pluginRelaunch, relaunch))
	level := slog.LevelDebug
	if !m.launchCheckWaiting {
		level = slog.LevelInfo
	}
	m.launchCheckWaiting = true
	m.log.Log(ctx, level, relaunchWaitLine, "error", err)
	return m.persist(ctx)
}

func (m *Machine) retryLaunchAtProbe(ctx context.Context, kind WakeKind, relaunch func(context.Context) error, err error) error {
	m.relaunchLater(m.deps.Timeouts.Probe, kind, m.retryHolding(m.pluginRelaunch, relaunch))
	return errors.Join(err, m.persist(ctx))
}

// admitClaim admits c to its tree's lifecycle (Store.AdmitClaim) and takes the epoch the lifecycle bound it to. A
// lifecycle that refuses the admission (its tree's cleanup reserved, say) answers its refusal as it is. Any other
// failure is a failed claim write: it is recorded and sorted as any claim write is (recorded, sortWriteFailure), so a
// refused admission rebuilds the claim from the store. A caller that retries an owed admission (retryOwed) gets
// ErrRetryOwedRelaunch for one.
func (m *Machine) admitClaim(ctx context.Context, request string, c Claim, retryOwed bool) error {
	bound, err := Claim{}, m.withheld()
	if err == nil {
		bound, err = m.deps.Store.AdmitClaim(ctx, c)
	}
	switch {
	case errors.Is(err, treelifecycle.ErrCleanupReserved), errors.Is(err, treelifecycle.ErrLifecycleAbsent),
		errors.Is(err, treelifecycle.ErrLifecycleClosed):
		return err
	case err != nil:
		m.recorded(ctx, err)
		if m.sortWriteFailure("AdmitClaim", err) == WriteOwed && retryOwed {
			return fmt.Errorf("%w: admit claim %s: %w", ErrRetryOwedRelaunch, m.claim.Token, err)
		}
		return m.clearRefused(request, err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowWritten(bound.State)
	m.claim.Over = bound.Over
	m.settleOwedWrite(ctx, "AdmitClaim")
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	return nil
}

// bindToTree admits a claim its tree's lifecycle never bound (a task-only process, whose claim the task roster
// admitted itself) to that lifecycle's current epoch, as an operator's retry admits it (revive, admitClaim), so
// that the launch check of its relaunch reads a bound claim. A lifecycle that refuses it (its tree's cleanup
// reserved, say) refuses the relaunch as the launch check refuses a bound claim's. In the window after a refused
// claim write it writes nothing and answers a routine wait until the window ends, as a spawn does.
func (m *Machine) bindToTree(ctx context.Context) error {
	if until, waits := m.writesWait(); waits {
		return wait.Routine(fmt.Errorf("admit claim %s to the lifecycle of tree %s: %w", m.claim.Token, m.claim.Tree, writesHeldUntil(until)))
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	return m.admitClaim(ctx, "bind", m.stored(), m.claim.BootRelaunchOwed)
}

const relaunchWaitLine = "supervise: the relaunch waits: the launch check holds it; trying it again at the probe interval"

const relaunchRefusedLine = "supervise: the lifecycle check of the retired process's relaunch failed; trying it again at the probe interval"

func (m *Machine) watchAgain() {
	if m.claim.Locator == nil {
		return
	}
	armed := func(kind TimerKind) bool {
		_, ok := m.timers[kind]
		return ok
	}
	switch m.claim.State {
	case StateLaunching, StateShimConnected:
		if !armed(TimerBoot) {
			m.arm(TimerBoot, m.deps.Timeouts.Boot, "")
		}
		if !armed(TimerRegistration) {
			m.armRegistration()
		}
	case StateRegistered:
		if !armed(TimerRegistration) {
			m.armRegistration()
		}
	}
	if p := m.claim.Pending; p != nil && !m.processGone && m.outstandingPrompt(p.ID) && p.ConfirmedAt.IsZero() && !armed(TimerTurn) {
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
}

type waitingRelaunch struct {
	retry           func(context.Context) error
	kind            WakeKind
	beforeAdmission ClaimState
	until           time.Time
	report          ReportWait
}

func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, relaunch func(context.Context) error) {
	m.claim.State = StateLaunching
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind}
	m.arm(TimerRelaunch, wait, "")
}

// RetryWaitingLaunch tries at once the launch that waits out its relaunch timer, as when the admission
// its start waited for is given. It answers whether a launch waited; a launch that waits for a report
// or waits out its launch failures keeps its timer.
func (m *Machine) RetryWaitingLaunch() bool {
	m.mu.Lock()
	defer m.unlock()
	m.section = "RetryWaitingLaunch"
	a, armed := m.timers[TimerRelaunch]
	if !armed || m.evicted.Load() || m.relaunch == nil || m.relaunch.report != (ReportWait{}) || !m.relaunch.until.IsZero() {
		return false
	}
	if a.cancel != nil {
		a.cancel.Stop()
	}
	go m.fire(Timer{Claim: m.claim.Token, Kind: TimerRelaunch, Generation: m.claim.Generation, Seq: a.seq, DeliveryID: a.deliveryID})
	return true
}

func (m *Machine) waitForReport(ctx context.Context, report ReportWait, again func(context.Context) error) error {
	m.disarm(TimerRelaunch)
	m.relaunch = &waitingRelaunch{report: report, kind: m.pluginRelaunch.waitsUnder(),
		retry: m.retryHolding(m.pluginRelaunch, again)}
	if m.claim.Locator == nil && m.claim.State != StateLaunching {
		m.claim.State = StateLaunching
		return m.persist(ctx)
	}
	return nil
}

func relaunchAgain(m *Machine, ctx context.Context, _ Event) error {
	relaunch := m.relaunch
	m.relaunch = nil
	return relaunch.retry(ctx)
}

func (c Claim) RunsNothing() bool { return RunsNothingState(c.State) }

func (c Claim) Gone() bool { return IsGone(c.State) }

func (m *Machine) Retree(ctx context.Context, tree string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "Retree"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if m.claim.Tree == tree {
		return nil
	}
	if !m.claim.RunsNothing() {
		return wait.Errorf("re-point claim %s from tree %s to %s: it is %s there", m.claim.Token, m.claim.Tree, tree, m.claim.State)
	}
	m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", tree)
	m.claim.Tree, m.claim.TreeEpoch = tree, 0
	return m.persist(ctx)
}

var ErrStepLeft = errors.New("the record no longer asks this claim for the step the request was made for")

type standingKey struct{}

type standing struct {
	stands func(context.Context) (bool, error)
	mu     sync.Mutex
	passed bool
}

func Standing(ctx context.Context, stands func(context.Context) (bool, error)) context.Context {
	return context.WithValue(ctx, standingKey{}, &standing{stands: stands})
}

func judgeStanding(ctx context.Context, token claim.Token, pass bool) error {
	s, ok := ctx.Value(standingKey{}).(*standing)
	if !ok {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passed {
		return nil
	}
	holds, err := s.stands(ctx)
	if err != nil {
		return fmt.Errorf("supervise: read again what the request on %s was made on: %w", token, err)
	}
	if !holds {
		return fmt.Errorf("supervise: claim %s: %w", token, ErrStepLeft)
	}
	s.passed = pass
	return nil
}

func startCancelled(ctx context.Context) {
	if s, ok := ctx.Value(standingKey{}).(*standing); ok {
		s.mu.Lock()
		s.passed = true
		s.mu.Unlock()
	}
}
