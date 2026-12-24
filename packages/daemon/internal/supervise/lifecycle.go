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
		return m.writeUnanswered("AdmitClaim", err)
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
		err := m.settle(ctx)
		admissionLanded := false
		if err == nil {
			switch held := m.startHolds(ctx, start); {
			case errors.Is(held, ErrStartLeft):
				m.log.Info("supervise: the start whose launch waited out the window is of work its issue has left; the claim stays as the request found it, with no process started",
					"state", found, "error", held)
				return held
			case held != nil:
				m.log.Warn("supervise: the read of the work of the start whose launch waited out the window failed; it is read again at the probe interval",
					"state", found, "error", held)
				m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, newSession, from, admitted)
				return nil
			}
			err = m.revive(ctx, request, exempt, requested, nil, start, newSession, from, func() {
				admissionLanded = true
				if admitted != nil {
					admitted()
				}
			})
		}
		if m.relaunch != nil || !m.launchUnmade(ctx, err, found) {
			return err
		}
		m.log.Warn("supervise: the store did not answer the launch made at the window's end; trying it again at the probe interval",
			"request", request, "state", found, "error", err)
		if admissionLanded {
			return m.retryLaunchAtProbe(ctx, WakeLaunch, from, func(ctx context.Context) error {
				return m.launchAfter(ctx, false, exempt, false, nil, noEnd, from)
			}, err)
		}
		m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, newSession, from, admitted)
		return nil
	})
	m.relaunch.beforeAdmission = found
}

func (m *Machine) endBootRelaunch(ctx context.Context, err error) {
	if !m.bootRelaunching {
		return
	}
	if m.relaunch == nil && m.relaunchUnmade(ctx, err) {
		m.relaunchUnfinishedAtProbe(err)
	}
	m.bootRelaunching = false
}

func (m *Machine) relaunchUnmade(ctx context.Context, err error) bool {
	return m.launchUnmade(ctx, err, StateQueued)
}

func (m *Machine) launchUnmade(ctx context.Context, err error, state ClaimState) bool {
	return errors.As(err, new(storeUnanswered)) && ctx.Err() == nil && m.refusal == nil &&
		!errors.Is(err, ErrStartLeft) && !treeRefusal(err) && !errors.As(err, new(*RefusedError)) &&
		m.claim.State == state && m.claim.Locator == nil
}

func (m *Machine) relaunchUnfinishedAtProbe(err error) {
	m.log.Warn("supervise: the store did not answer the boot's relaunch of a launch the previous daemon left; trying it again at the probe interval",
		"error", err)
	m.relaunchLater(m.deps.Timeouts.Probe, WakeLaunch, m.claim.LaunchFrom, func(ctx context.Context) error {
		m.claim.State, m.bootRelaunchOwed = StateQueued, true
		defer func() { m.bootRelaunchOwed = false }()
		if err := m.settle(ctx); err != nil {
			return err
		}
		return spawn(m, ctx, RequestSpawn{Claim: m.claim.Token, Unfinished: true})
	})
	m.relaunch.beforeAdmission = StateQueued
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
		if !treeRefusal(err) {
			return storeUnanswered{err}
		}
		if m.spendStart() {
			return errors.Join(err, m.persistSpentStart(ctx))
		}
		return err
	}
	if errors.Is(err, treelifecycle.ErrEpochStale) && (from.StartRow == 0 || (!m.claim.Start.ownsWork() && m.claim.Start.Fence.Special == "")) {
		start, open, read := m.openRunTask(ctx)
		if read != nil {
			m.log.Warn("supervise: the read of whether the task the claim holds is of the tree's open run failed, where its relaunch's epoch is stale; trying the relaunch again at the probe interval",
				"error", read)
			return m.retryLaunchAtProbe(ctx, kind, from, relaunch, storeUnanswered{read})
		}
		if open {
			return m.admitForOpenRun(ctx, kind, from, relaunch, start, err)
		}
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

func (m *Machine) openRunTask(ctx context.Context) (StartWork, bool, error) {
	p := m.claim.Pending
	if p == nil {
		return StartWork{}, false, nil
	}
	root := m.rootTaskOfRun(*p)
	if p.Phase == "" && p.RetroRun == 0 && !p.RetroWake() && p.CheckLook.Look <= 0 && !root {
		return StartWork{}, false, nil
	}
	holds, err := m.pendingWorkHolds(ctx)
	if err == nil && holds && root {
		holds, err = m.rootRunHolds(ctx, *p)
	}
	if err != nil || !holds {
		return StartWork{}, false, err
	}
	if p.Phase == "" {
		return StartWork{Agent: p.Agent}, true, nil
	}
	return StartWork{Phase: p.Phase, Generation: p.Generation, PlanTask: p.PlanTask, Agent: p.Agent}, true, nil
}

func (m *Machine) rootTaskOfRun(d Delivery) bool {
	return d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

func (m *Machine) rootRunHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.RootRunHears == nil {
		return false, nil
	}
	holds, err := m.deps.RootRunHears(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the root of %s stands in run %d and has an architect to hear its task: %w", m.claim.Token, d.Generation, err)
	}
	return holds, nil
}

func (m *Machine) admitForOpenRun(ctx context.Context, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error, start StartWork, stale error) error {
	m.log.Info("supervise: the tree reopened at a later epoch while the claim's launch waited, and the claim holds a task of the open run; admitting it at the open epoch for that task",
		"error", stale, "delivery", m.claim.Pending.ID, "phase", string(start.Phase), "generation", start.Generation, "agent", string(start.Agent))
	admitted := false
	m.claim.State = StateQueued
	err := m.revive(ctx, "relaunch", false, true, nil, start, "", AutomaticLaunch(), func() {
		admitted = true
		m.claim.State = StateLaunching
		m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
	})
	if err == nil || admitted || m.relaunch != nil || m.refusal != nil {
		return err
	}
	if m.launchUnmade(ctx, err, StateQueued) || errors.Is(err, ErrForgetWaitsForRole) {
		m.log.Warn("supervise: the admission at the open epoch waits; trying the relaunch again at the probe interval", "error", err)
		return m.retryLaunchAtProbe(ctx, kind, from, relaunch, err)
	}
	m.claim.State = StateLaunching
	return errors.Join(err, m.ended(ctx, daemonEnd, stopOwed))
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
	retry           func(context.Context) error
	kind            WakeKind
	until           time.Time
	boot            bool
	beforeAdmission ClaimState
}

func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error) {
	m.claim.State, m.claim.LaunchFrom = StateLaunching, from
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind, boot: m.bootRelaunching}
	m.arm(TimerRelaunch, wait, "")
}

func relaunchAgain(m *Machine, ctx context.Context, _ Event) error {
	relaunch := m.relaunch
	m.relaunch = nil
	m.bootRelaunching = relaunch.boot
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
