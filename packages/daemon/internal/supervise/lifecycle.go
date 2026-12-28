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

// StartKind names the class of start a claim serves, so that a relaunch judges the launch as the
// outbox judged the row it came from. A check look, a checker's wait start and a retro after a close
// each run on an issue that is out of the workflow on purpose.
type StartKind string

const (
	StartOrdinary        StartKind = ""
	StartCheckLook       StartKind = "check_look"
	StartCheckerWait     StartKind = "checker_wait"
	StartRetroAfterClose StartKind = "retro_after_close"
)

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
}

func (m *Machine) revive(ctx context.Context, request string, exempt, requested bool, place *wakepace.Place, start StartWork, session reviveSession, admitted func()) error {
	another := m.claim.SessionOfAnotherAgent(start.Agent)
	leave := another || session.replacementReason != ""
	if leave {
		if err := m.mayForget(ctx, request); err != nil {
			return err
		}
	}
	if until, waits := m.writesWait(); waits {
		m.reviveAfterWindow(until, request, exempt, requested, start, session, admitted)
		return nil
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	c.Start = start.kept()
	c.ProjectReleaseStopped = false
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
	}
	if session.newCodexHome || another {
		c.authorizeFreshCodexLaunch()
	}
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
		return m.writeFailed("AdmitClaim", err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState, m.claim.Over = bound.State, bound.Over
	m.settleOwedWrite(ctx, "AdmitClaim")
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	m.claim.Start, m.claim.ProjectReleaseStopped = start.kept(), false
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
	if admitted != nil {
		admitted()
	}
	return m.launchAfter(ctx, false, exempt, requested, place, noEnd)
}

// MoveToIssueTree admits a queued claim again, as a start does, when its issue is now in another tree, so the
// store moves the claim to that tree (Store.AdmitClaim) and the claim's next process starts there.
func (m *Machine) MoveToIssueTree(ctx context.Context, tree string) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if m.claim.Tree == tree || m.claim.State != StateQueued || !m.claim.Launched() {
		return nil
	}
	if err := m.withheld(); err != nil {
		return err
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	bound, err := m.deps.Store.AdmitClaim(ctx, c)
	switch {
	case errors.Is(err, treelifecycle.ErrCleanupReserved), errors.Is(err, treelifecycle.ErrLifecycleAbsent),
		errors.Is(err, treelifecycle.ErrLifecycleClosed):
		return err
	case err != nil:
		m.recorded(ctx, err)
		return m.writeFailed("AdmitClaim", err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState, m.claim.Over = bound.State, bound.Over
	m.settleOwedWrite(ctx, "AdmitClaim")
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	return nil
}

func (c Claim) SessionOfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(c.SessionAgent, agent)
}

func otherAgent(held, agent plan.AgentID) bool {
	return agent != "" && held != "" && held != agent
}

func (m *Machine) reviveAfterWindow(until time.Time, request string, exempt, requested bool, start StartWork, session reviveSession, admitted func()) {
	found := m.claim.State
	m.log.Info("supervise: the launch waits out the window after a refused claim write; it is made at the window's end",
		"request", request, "state", found, "writesWaitUntil", until)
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
		return m.revive(ctx, request, exempt, requested, nil, start, session, admitted)
	})
}

func (m *Machine) checkLaunch(ctx context.Context) error {
	return m.deps.Store.CheckLaunch(ctx, m.claim)
}

func (m *Machine) relaunchRefused(ctx context.Context, kind WakeKind, relaunch func(context.Context) error, err error) error {
	if m.claim.Locator != nil || !slices.Contains(live, m.claim.State) {
		if (errors.Is(err, treelifecycle.ErrCleanupReserved) || errors.Is(err, treelifecycle.ErrEpochStale) ||
			errors.Is(err, treelifecycle.ErrLifecycleClosed) || errors.Is(err, treelifecycle.ErrLifecycleAbsent)) && m.spendStart() {
			return errors.Join(err, m.persistSpentStart(ctx))
		}
		return err
	}
	if errors.Is(err, treelifecycle.ErrCleanupReserved) {
		m.log.Warn("supervise: the tree's cleanup is reserved and the retired process is stopped; ending the claim's session for the tree's close", "error", err)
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
	retry  func(context.Context) error
	kind   WakeKind
	until  time.Time
	report ReportWait
}

func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, relaunch func(context.Context) error) {
	m.claim.State = StateLaunching
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind}
	m.arm(TimerRelaunch, wait, "")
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
