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
	Fence      StartFence `json:"-"`
}

type StartSpecial string

const (
	StartRetro     StartSpecial = "retro"
	StartRetroWake StartSpecial = "retro_wake"
	StartCheckLook StartSpecial = "check_look"
	StartCheckWake StartSpecial = "check_wake"
)

type StartFence struct {
	Role      claim.Role   `json:"role,omitempty"`
	Special   StartSpecial `json:"special,omitempty"`
	RetroRun  RetroRun     `json:"retroRun,omitempty"`
	CheckLook CheckLook    `json:"checkLook,omitzero"`
	LookID    string       `json:"lookId,omitempty"`
}

func (start StartWork) kept() StartWork {
	start.Agent = ""
	return start
}

func (start StartWork) ownsWork() bool {
	return start.Phase != ""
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

func (m *Machine) specialStartHolds(ctx context.Context, start StartWork) (bool, error) {
	fence := start.Fence
	switch fence.Special {
	case StartCheckLook:
		if fence.CheckLook.Look <= 0 || fence.CheckLook.OpenedAt.IsZero() || fence.LookID == "" {
			return false, nil
		}
		if m.deps.LookHolds != nil {
			return m.deps.LookHolds(ctx, m.claim.Issue, m.claim.Role, fence.CheckLook, fence.LookID)
		}
	case StartRetro:
		if fence.RetroRun == 0 {
			return false, nil
		}
	case StartRetroWake:
		if fence.Role != claim.RoleArchitect {
			return false, nil
		}
	case StartCheckWake:
		if fence.CheckLook.Look != 0 || fence.CheckLook.OpenedAt.IsZero() || fence.Role == "" {
			return false, nil
		}
	default:
		return false, nil
	}
	if fence.Special != StartCheckLook && m.deps.SpecialStartHolds != nil {
		return m.deps.SpecialStartHolds(ctx, m.claim.Issue, m.claim.Token, start)
	}
	return m.deps.LeftWorkflow == nil, nil
}

func (m *Machine) revive(ctx context.Context, request string, exempt, requested bool, place *wakepace.Place, start StartWork, newSession string,
	from LaunchFrom, admitted func()) error {
	another := m.claim.SessionOfAnotherAgent(start.Agent)
	leave := another || newSession != ""
	if leave {
		if err := m.mayForget(ctx, request); err != nil {
			return err
		}
	}
	if until, waits := m.writesWait(); waits && !m.askedWrites {
		m.reviveAfterWindow(until, request, exempt, requested, start, newSession, from, admitted)
		return nil
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	c.Start = start.kept()
	if c.UnfinishedLaunch() {
		c.LaunchFrom = from
	} else {
		c.LaunchFrom = LaunchFrom{}
	}
	c.ProjectReleaseStopped = false
	held := m.claim.SessionAgent
	var abandoned AbandonedSession
	if leave {
		why := newSession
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
	m.claim.MessageMarkAt = bound.MessageMarkAt
	m.rowState, m.claim.Over = bound.State, bound.Over
	m.settleOwedWrite(ctx, "AdmitClaim")
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	m.claim.Start, m.claim.ProjectReleaseStopped = start.kept(), false
	m.claim.LaunchFrom = c.LaunchFrom
	if another {
		m.log.Info("supervise: the step this start is for is another agent's than the one whose session the claim holds, so it starts in a new session",
			"request", request, "agent", start.Agent, "sessionAgent", held, "session", m.claim.Session)
		m.lostCause = ""
	}
	if leave {
		m.forget(abandoned)
	}
	if start.Agent != "" {
		m.claim.SessionAgent = start.Agent
	}
	if admitted != nil {
		admitted()
	}
	if until, waits := m.writesWait(); waits {
		m.log.Info("supervise: the claim is admitted; its launch waits out the window after a refused claim write and is made at the window's end",
			"request", request, "writesWaitUntil", until)
		m.relaunchLater(until.Sub(m.deps.Clock.Now()), m.pluginRelaunch.waitsUnder(), from, m.retryHolding(m.pluginRelaunch,
			func(ctx context.Context) error { return m.launchAfter(ctx, false, exempt, requested, nil, noEnd, from) }))
		return m.persist(ctx)
	}
	return m.launchAfter(ctx, false, exempt, requested, place, noEnd, from)
}

func (c Claim) SessionOfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(c.SessionAgent, agent)
}

func otherAgent(held, agent plan.AgentID) bool {
	return agent != "" && held != "" && held != agent
}

func (m *Machine) reviveAfterWindow(until time.Time, request string, exempt, requested bool, start StartWork, newSession string, from LaunchFrom, admitted func()) {
	found := m.claim.State
	m.log.Info("supervise: the launch waits out the window after a refused claim write; it is made at the window's end",
		"request", request, "state", found, "writesWaitUntil", until)
	m.relaunchLater(until.Sub(m.deps.Clock.Now()), WakeLaunch, from, func(ctx context.Context) error {
		m.claim.State = found
		switch err := m.startHolds(ctx, start); {
		case errors.Is(err, ErrStartLeft):
			m.log.Info("supervise: the start whose launch waited out the window is of work its issue has left; the claim stays as the request found it, with no process started",
				"state", found, "error", err)
			return nil
		case err != nil:
			m.log.Warn("supervise: the read of the work of the start whose launch waited out the window failed; it is read again at the probe interval",
				"state", found, "error", err)
			m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, newSession, from, admitted)
			return nil
		}
		return m.revive(ctx, request, exempt, requested, nil, start, newSession, from, admitted)
	})
}

func treeRefusal(err error) bool {
	return errors.Is(err, treelifecycle.ErrCleanupReserved) || errors.Is(err, treelifecycle.ErrEpochStale) ||
		errors.Is(err, treelifecycle.ErrLifecycleClosed) || errors.Is(err, treelifecycle.ErrLifecycleAbsent)
}

func (m *Machine) checkLaunch(ctx context.Context) error {
	return m.deps.Store.CheckLaunch(ctx, m.claim)
}

func (m *Machine) relaunchRefused(ctx context.Context, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error, err error) error {
	if m.claim.Locator != nil || !slices.Contains(live, m.claim.State) {
		if treeRefusal(err) && m.spendStart() {
			return errors.Join(err, m.persistSpentStart(ctx))
		}
		return err
	}
	if treeRefusal(err) {
		m.log.Warn("supervise: the tree's lifecycle refuses the relaunch of a claim whose process is let go; ending the claim's session", "error", err)
		return errors.Join(err, m.ended(ctx, daemonEnd, stopOwed))
	}
	if !wait.OnlyRoutine(err) {
		m.launchCheckWaiting = false
		m.log.Warn(relaunchRefusedLine, "error", err)
		return m.retryLaunchAtProbe(ctx, kind, from, relaunch, err)
	}
	m.relaunchLater(m.deps.Timeouts.Probe, kind, from, m.retryHolding(m.pluginRelaunch, relaunch))
	level := slog.LevelDebug
	if !m.launchCheckWaiting {
		level = slog.LevelInfo
	}
	m.launchCheckWaiting = true
	m.log.Log(ctx, level, relaunchWaitLine, "error", err)
	return m.persist(ctx)
}

func (m *Machine) retryLaunchAtProbe(ctx context.Context, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error, err error) error {
	m.relaunchLater(m.deps.Timeouts.Probe, kind, from, m.retryHolding(m.pluginRelaunch, relaunch))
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
	retry func(context.Context) error
	kind  WakeKind
	until time.Time
}

func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error) {
	m.claim.State, m.claim.LaunchFrom = StateLaunching, from
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind}
	m.arm(TimerRelaunch, wait, "")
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
