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

// StartObligation is the exact open episode whose work raised a launch. It remains bound to
// that work across parks and restarts, even when the claim normally serves a different issue.
type StartObligation struct {
	Project    string `json:"project,omitempty"`
	Issue      string `json:"issue,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Episode    int64  `json:"episode,omitempty"`
}

// Valid reports whether the complete identity names one durable obligation episode.
func (o StartObligation) Valid() bool {
	return strings.TrimSpace(o.Project) != "" && strings.TrimSpace(o.Issue) != "" &&
		o.Generation > 0 && o.Generation <= uint64(1<<63-1) &&
		strings.TrimSpace(o.Kind) != "" && strings.TrimSpace(o.Subject) != "" && o.Episode > 0
}

// StartWork is the work a workflow start brings its claim back for: the phase, run and optional
// task its outbox row was queued for (record.SuperviseRequest), which the spawn, the
// rule's resume and the retry it asks for carry (RequestSpawn, RequestRuleResume, RequestRetry).
// The start's runner judges it on its own read of the record, which the workflow's move of the
// issue does not wait on: a move that commits after that read and before the claim is brought back
// would leave a process started for work the issue has left, which nothing then stops, since no
// move stops a worker. So the machine judges it again under its own lock, with the one answer a
// queued task is judged by (Deps.StepStands: the claim's run of that phase and run still stands):
// where the request brings the claim back (startHolds), and where each wait of the launch it
// raised ends (startLeftWhileParked), for which the claim keeps it, written with its launching
// write (Claim.Start). The zero StartWork — an operator's request, a start of no phase — is judged
// by nothing.
//
// Agent is the agent of the step the start is a run of (record.SuperviseRequest.Agent,
// plan.Agent.ID), "" for a start of no step's agent. The admission that brings the claim back
// leaves the claim's session behind first where it is another agent's, and records Agent as the
// agent of the session it begins or takes (Claim.SessionAgent, revive). The claim keeps the
// start's phase, run, plan task and original obligation, but not its agent: the wait judges the
// work and retains the obligation identity, while admission chooses the session's agent.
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

// ErrStartLeft is a start the machine judged no longer the work of its claim's issue
// (startHolds): the step of the phase and the run the start was queued for no longer stands. The
// decision changes nothing of the claim and starts no process; the start's runner starts no
// process either, and finishes its row once the claim has taken any re-admission the row carries
// (Machine.TakeReadmission), which can end a hold of its failed launches (internal/daemon's
// outbox).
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

func (m *Machine) revive(ctx context.Context, request string, exempt, requested bool, place *wakepace.Place, start StartWork, newSession string, admitted func()) error {
	another := m.claim.SessionOfAnotherAgent(start.Agent)
	leave := another || newSession != ""
	if leave {
		if err := m.mayForget(ctx, request); err != nil {
			return err
		}
	}
	if until, waits := m.writesWait(); waits {
		m.reviveAfterWindow(until, request, exempt, requested, start, newSession, admitted)
		return nil
	}
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	c.Start = start.kept()
	c.StepSuspended = false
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
	m.rowState = bound.State
	if len(m.owedStops()) == 0 {
		m.settleOwedWrite(ctx, "AdmitClaim")
	}
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	m.claim.Start, m.claim.StepSuspended = start.kept(), false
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
	return m.launchAfter(ctx, false, exempt, requested, place, noEnd)
}

// SessionOfAnotherAgent is whether the claim's session is the session of another agent than agent,
// the agent of the step a start is a run of (StartWork.Agent): both are recorded and they differ.
// A start that names no agent, and a claim that records none, take the session the claim holds.
func (c Claim) SessionOfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(c.SessionAgent, agent)
}

func otherAgent(held, agent plan.AgentID) bool {
	return agent != "" && held != "" && held != agent
}

func (m *Machine) reviveAfterWindow(until time.Time, request string, exempt, requested bool, start StartWork, newSession string, admitted func()) {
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
			m.reviveAfterWindow(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), request, exempt, requested, start, newSession, admitted)
			return nil
		}
		return m.revive(ctx, request, exempt, requested, nil, start, newSession, admitted)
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
		m.log.Warn("supervise: the tree's cleanup is reserved and the retired process is stopped; suspending the claim for the tree's close", "error", err)
		return errors.Join(err, m.suspended(ctx, SuspendedByDaemon, nil, stopOwed))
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
	retry func(context.Context) error
	kind  WakeKind
	until time.Time
}

func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, relaunch func(context.Context) error) {
	m.claim.State = StateLaunching
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind}
	m.arm(TimerRelaunch, wait, "")
}

func relaunchAgain(m *Machine, ctx context.Context, _ Event) error {
	relaunch := m.relaunch
	m.relaunch = nil
	if m.held != nil {
		return m.suspendedFor(ctx, *m.held, true, stopOwed)
	}
	return relaunch.retry(ctx)
}

// RunsNothing is whether the claim is in a state with no process of its own (RunsNothingStates):
// only such a claim may move to another tree.
func (c Claim) RunsNothing() bool { return slices.Contains(runsNothing, c.State) }

// Gone is whether the claim is suspended, failed or retired (GoneStates): its process has been
// let go, so a project's pause has nothing of it to stop.
func (c Claim) Gone() bool { return IsGone(c.State) }

// Retree re-points a claim to tree, the tree its issue belongs to now: a child of a closed tree
// re-admitted as a root of its own keeps its roles' claims, which still name the tree it left. The
// claim drops its old tree's epoch, so its next start binds the new tree's lifecycle and launches
// in the new tree's resources, and keeps its session: the session is the issue's, on the host under
// tmux, and under a sandbox in the runtime's session database (runtime.kubernetes.session_store
// postgres), which every tree's pods read, so it resumes in the new tree while the old tree
// lingers, whatever the old tree's cleanup takes. Only a claim that runs nothing is re-pointed; one
// whose process still runs in the old tree is a wait (wait.ErrWaiting): the new tree's start
// suspends it first, keeping its session, and waits for that suspension to land (the daemon's
// outbox, stopElsewhere).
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

// ErrStepLeft is a machine's refusal of a request whose reading of the record no longer holds
// under the machine's lock, or at the cancel of a start in flight (Standing). The claim no
// longer works the step the request was made for. Nothing of the claim changed.
var ErrStepLeft = errors.New("the record no longer asks this claim for the step the request was made for")

type standingKey struct{}

type standing struct {
	stands func(context.Context) (bool, error)
	mu     sync.Mutex
	passed bool
}

// Standing is ctx carrying stands, the check that a claim still works the role's step.
// The route reads the worker before taking any lock. The machine checks that reading again
// before acting and returns ErrStepLeft if it no longer holds. It normally checks under its lock.
//
// The first act that passes commits the request. Later acts of that request do not check again,
// so a move after that act cannot leave the request half done. For a suspension that cancels a
// start in flight, the check at the cancel commits the request before it takes the lock (Handle,
// startCancelled). If the suspension cancels no start, it checks again under the lock.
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
