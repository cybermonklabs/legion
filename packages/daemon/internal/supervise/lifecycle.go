package supervise

import (
	"context"
	"errors"
	"fmt"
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

// The tree lifecycle (internal/treelifecycle) is the store's barrier between a tree's runnable
// work and its cleanup, under every runtime. A claim is bound to its tree's open epoch when it is
// admitted (Store.AdmitClaim) and every launch rechecks that binding (Store.CheckLaunch) before it
// persists StateLaunching or calls the runtime. A reserved cleanup answers either with
// treelifecycle.ErrCleanupReserved, a wait that charges no budget and changes nothing but a claim
// whose process a retirement already stopped (relaunchRefused); the start that met it retries once
// the cleanup confirmed and a fresh admission opened the next epoch.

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

// StartWork is the work a workflow start brings its claim back for. Phase, generation and task
// describe ordinary work, which startHolds rechecks when the request arrives and after a wait.
// Fence names the selected entry and role, or exact work outside the phase steps. The claim
// keeps the work with LaunchFrom so a try can recheck it after the outbox row is gone.
// Obligation is the exact open episode whose work raised the launch (StartObligation).
//
// Agent is the agent of the step the start is a run of (record.SuperviseRequest.Agent,
// plan.Agent.ID), "" for a start of no step's agent. The admission that brings the claim back
// leaves the claim's session behind first where it is another agent's, and records Agent as the
// agent of the session it begins or takes (Claim.SessionAgent, revive). The claim keeps the
// start's work (Claim.Start), its original obligation included, but not Agent: the launch gate
// judges the work and retains the obligation identity, and the session's agent is decided at
// admission.
type StartWork struct {
	Phase      phase.Phase
	Generation uint64
	PlanTask   string
	Agent      plan.AgentID
	Obligation StartObligation
	Fence      StartFence `json:"-"`
}

// StartSpecial names the authority that rechecks a start outside the phase steps.
type StartSpecial string

const (
	StartRetro     StartSpecial = "retro"
	StartRetroWake StartSpecial = "retro_wake"
	StartCheckLook StartSpecial = "check_look"
	StartCheckWake StartSpecial = "check_wake"
)

// StartFence names a start's role and optional phase entry. A nonempty Special selects its own
// record: RetroRun for a retro, the tree generation in StartWork for a retro wake,
// CheckLook and LookID for a look, or CheckLook.OpenedAt alone for a wake between looks.
type StartFence struct {
	Entry        int64        `json:"entry,omitempty"`
	Role         claim.Role   `json:"role,omitempty"`
	ReportedJoin bool         `json:"reportedJoin,omitempty"`
	Special      StartSpecial `json:"special,omitempty"`
	RetroRun     RetroRun     `json:"retroRun,omitempty"`
	CheckLook    CheckLook    `json:"checkLook,omitzero"`
	LookID       string       `json:"lookId,omitempty"`
}

// kept is start as the claim keeps it (Claim.Start), without its admission-only agent.
func (start StartWork) kept() StartWork {
	start.Agent = ""
	return start
}

// ownsWork is whether start names work the launch gate judges it at (admitTry): a special
// authority, which its own record judges (specialStartHolds), or a phase, whose run the start's
// task, role and entry select (TryFacts.StartStands). A start that names a plan task or an entry
// and no phase, as a root architect's names its entry, is judged at no work of its own, since a
// delivery of no phase is never put to the step's answer (stepStands): the gate lets its launch go
// on for the task the claim holds. A workflow launch that owns work is judged only at that work
// and cannot be traded for another task the claim holds (relaunchRefused), and a start of other
// work waits behind its unfinished launch (startWaitsBehindLaunch); a launch that owns none is
// neither.
func (start StartWork) ownsWork() bool {
	return start.Fence.Special != "" || start.Phase != ""
}

// ErrStartLeft is a start the machine judged no longer the work of its claim's issue
// (startHolds): the step of the phase and the run the start was queued for no longer stands. The
// decision changes nothing of the claim and starts no process; the start's runner starts no
// process either, and finishes its row once the claim has taken any re-admission the row carries
// (Machine.TakeReadmission), which can end a hold of its failed launches (internal/daemon's
// outbox).
var ErrStartLeft = errors.New("this start's step no longer stands: its run ended, its task is held, or its phase or generation changed")

// startHolds is ErrStartLeft where start's work is not the work of the claim's issue now
// (stepStands), nil where it is or names none, and the read's error where the record could not be
// read. It runs under the machine's lock, before anything of the claim changes.
func (m *Machine) startHolds(ctx context.Context, start StartWork) error {
	holds, err := m.stepStands(ctx, Delivery{Phase: start.Phase, Generation: start.Generation, PlanTask: start.PlanTask,
		Role: start.Fence.Role, Entry: start.Fence.Entry, ReportedJoin: start.Fence.ReportedJoin})
	if err != nil {
		return err
	}
	if !holds {
		return fmt.Errorf("start of %s for phase %s of run %d: %w", m.claim.Token, start.Phase, start.Generation, ErrStartLeft)
	}
	return nil
}

// specialStartHolds checks the accepted launch's work, not the task the claim may now hold.
func (m *Machine) specialStartHolds(ctx context.Context, start StartWork) (bool, error) {
	fence := start.Fence
	switch fence.Special {
	case StartCheckLook:
		if fence.CheckLook.Look <= 0 || fence.CheckLook.OpenedAt.IsZero() || fence.LookID == "" {
			return false, nil
		}
		if m.deps.LookHolds != nil {
			return m.deps.LookHolds(ctx, m.claim.Issue, fence.CheckLook, fence.LookID)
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
	// A supervisor without workflow readers has no record against which to check the work.
	return m.deps.LeftWorkflow == nil, nil
}

// revive binds an explicitly spawned, resumed or retried claim to the open tree epoch before
// launching. In-lifetime recovery only rechecks the bound epoch (checkLaunch), so an old launch
// cannot cross a cleanup confirmation into a later admission; a waiting launch whose bound epoch
// the tree closed and reopened is admitted again only for a task of the open run that a start of
// that run left on the claim (admitForOpenRun). request names the decision that brings the claim
// back, for a refusal and the line. exempt is whether the request that asked for it is one the
// wake pacing never makes wait (exemptWake); every caller reads it from its own event, so a request
// that carries no such field is paced. place is the place the request's caller already took for
// this launch in the pacing (RequestSpawn.Place), nil for every request that took none
// (launchAfter). start is the work a workflow start brings the claim back for,
// which its caller has judged already (startHolds), and the zero StartWork for an operator's
// request: the admission writes its phase and run as the claim's (Claim.Start), so each wait of
// the launch is judged where it ends (startLeftWhileParked), and an admission the lifecycle
// refuses leaves the claim's own as it was.
//
// admitted, where a caller gives one, runs once the admission has bound the claim and before
// anything else of the start: it is where a caller puts what it may change only for a claim
// that is being run again, since an admission the lifecycle refuses leaves the claim exactly as
// it was (retry, whose failure record, budgets and new session go there).
//
// A decision that brings the claim back leaves its session behind here, for both causes: a session
// that is another agent's than start's (SessionOfAnotherAgent), and a session a caller asks to
// leave for a new one (newSession, retry's fresh session), another agent's reason winning where
// both hold. The forget is written on the claim the admission writes (forgetStored), so a relaunch
// from the row before the launch's first write spawns start's agent in a session of its own and
// never resumes the one left behind. A start that names an agent for a claim holding no session
// leaves no session but has the admission record that agent the same way, so a never-launched
// claim's row names its first agent. A caller that asks to resume a session the claim does not hold
// refuses nothing the admission will leave (resumeRefusal). A session the claim does not hold is
// left only once nothing of its role still leads to the process under it (mayForget), which is
// judged before the admission; until then the
// decision is refused and the claim left as it was. A refused admission leaves the session and the
// record of its agent as they were, as it leaves the rest of the claim, so the agent that session
// is of still resumes it at its own next start. It runs only on a claim that runs nothing —
// queued or failed — so the forget writes no record of a process that still runs.
//
// The claims it starts — spawned, retried, given a fresh session — record no process, so its
// launch lets none go and records nothing of one (noEnd). Each was raised by a request, which the
// pod's start gate puts first among the starts waiting in the claim's pod (launchAfter's
// requested, podQueue.next).
//
// The admission writes the claim as memory holds it, normalized as every claim write is
// (stored), so one that lands is the repair of any claim write the machine owed
// (settleOwedWrite). Its failure is put to the rule (writeUnanswered), but for the tree lifecycle's
// own answers, which keep their handling: a reserved cleanup, a lifecycle that is absent, its row
// missing among them, or one whose cleanup is confirmed is returned as it is, the claim left
// exactly as it was. A failure the rule owes owes nothing: nothing of this decision has reached
// memory before the admission lands — the forget, the record of
// start's agent and admitted all run after it — so memory is what the row holds. An admission
// that lands gives memory the message mark its row holds after the write (Store.AdmitClaim): the
// write ends the row's mark where it moves the row into queued from another state, as a launch
// waiting across its tree's close is admitted (admitForOpenRun), and keeps one a wake made on a row
// already queued. Memory takes the row's answer rather than guess which the row held from the last
// claim write it saw answered (rowState): a write whose commit's answer was lost leaves that guess
// wrong.
//
// A revive in the window after a refused claim write's read of a start the daemon raised makes no
// write and answers the window's wait (writesHeldUntil), so whoever raised it makes it again at the
// window's end: the outbox runs a start's row again then, the end of a decision of the boot's
// relaunch arms that relaunch at the window's end (endBootRelaunch), and a launch the machine makes
// for itself waits for it (admitForOpenRun). A start a person, the controller or an architect
// asked (Machine.askedWrites) is done when asked: its admission passes the window (withheld), and
// its launch is made at the window's end, as a launch whose launching write the window held is
// made after it (relaunchLater): the claim is written launching with no process at once, so a
// restart inside the window relaunches it, and no process starts inside the window.
//
// from is where the launch the revive raises came from (LaunchFrom), which the launch gate weighs
// at each of its tries (admitTry).
func (m *Machine) revive(ctx context.Context, request string, exempt bool, place *wakepace.Place, start StartWork, newSession string,
	from LaunchFrom, admitted func()) error {
	another := m.claim.SessionOfAnotherAgent(start.Agent)
	leave := another || newSession != ""
	if leave {
		if err := m.mayForget(ctx, request); err != nil {
			return err
		}
	}
	if until, waits := m.writesWait(); waits && !m.askedWrites {
		return writesHeldUntil(until)
	}
	// The admission writes the claim row alone, so a take-back the claim must carry goes first
	// (carryPending, writeCarried).
	if err := m.writeCarried(ctx); err != nil {
		return err
	}
	c := m.stored()
	c.Start = start.kept()
	if c.UnfinishedLaunch() || c.OwedBootRelaunch() {
		// When admission replaces a held launch, its provenance must already agree with the
		// admitted work if the daemon stops before the next try is written.
		c.LaunchFrom = from
	} else {
		c.LaunchFrom = LaunchFrom{}
	}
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
	// A refusal this decision met stands for the admission too, which reaches no store.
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
	// The admission's write answers the over mark of the row it left, as every claim write does
	// (Store.AdmitClaim, writeClaim): a claim admitted queued on an issue that has left the workflow
	// is over at once. It answers the row's message mark too, which the write never sets from the
	// claim it is sent.
	m.claim.MessageMarkAt = bound.MessageMarkAt
	m.rowState, m.claim.Over = bound.State, bound.Over
	m.settleOwedWrite(ctx, "AdmitClaim")
	m.recorded(ctx, nil)
	if m.claim.Tree != bound.Tree {
		m.log.Info("supervise: the claim's issue moved to another tree", "from", m.claim.Tree, "to", bound.Tree)
	}
	m.claim.Tree, m.claim.TreeEpoch = bound.Tree, bound.TreeEpoch
	m.claim.Start = start.kept()
	m.claim.LaunchFrom = c.LaunchFrom
	if another {
		m.log.Info("supervise: the step this start is for is another agent's than the one whose session the claim holds, so it starts in a new session",
			"request", request, "agent", start.Agent, "sessionAgent", held, "session", m.claim.Session)
		// The cause of a forget the machine keeps is the earlier agent's too, where its fresh session
		// never registered (Machine.lostCause): the new agent's launch is built with none, even where
		// no session was dropped.
		m.lostCause = ""
	}
	if leave {
		// The forget the admission wrote on the row now reaches memory (forget).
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
			func(ctx context.Context) error { return m.launchAfter(ctx, false, exempt, true, nil, noEnd, from) }))
		return m.persist(ctx)
	}
	return m.launchAfter(ctx, false, exempt, true, place, noEnd, from)
}

// SessionOfAnotherAgent is whether the claim's session is the session of another agent than agent,
// the agent of the step a start is a run of (StartWork.Agent): both are recorded and they differ.
// A start that names no agent, and a claim that records none, take the session the claim holds.
func (c Claim) SessionOfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(c.SessionAgent, agent)
}

// otherAgent is whether held, an agent a claim recorded, and agent are two agents: both are
// recorded, since "" names none (plan.AgentID), and they differ.
func otherAgent(held, agent plan.AgentID) bool {
	return agent != "" && held != "" && held != agent
}

// endBootRelaunch ends a decision of the boot's relaunch of a launch it released
// (Machine.bootRelaunching): the relaunch itself (RequestSpawn.Unfinished), or the retry the
// machine armed for it (bootRelaunchDue), err being what the decision answers. Handle calls it as
// the decision ends, whichever step returned. What it reads is the claim's mark of that relaunch
// owed (Claim.OwedBootRelaunch), which the store holds: a claim the decision launched, or let go,
// owes none (writeTry, letGo), and one a launch of this machine waits on is that launch's
// (launchMet). A claim still owed the relaunch after a decision an answer decided — a start whose
// work its issue left, the tree's refusal, a refusal of the machine's own — is owed it no more:
// the mark is cleared and written, and the claim is left to its next start, which the boot's start
// of the queued owners no longer passes over (BootRelaunchOwed). Any other such claim is owed the
// relaunch still, and nothing else makes it before the next boot (the supervisor logs a failed
// decision and drops its event, internal/daemon's decisionFailed), so its retry is armed
// (armBootRelaunch). A claim write the store refused is the rebuild's to settle, which reads the
// mark from the row (rebuild), and a decision the daemon's stop ended leaves the mark for the next
// boot.
func (m *Machine) endBootRelaunch(ctx context.Context, err error) error {
	relaunching := m.bootRelaunching
	m.bootRelaunching = false
	if !relaunching || !m.claim.OwedBootRelaunch() || m.launchMet() || m.refusal != nil || ctx.Err() != nil {
		return nil
	}
	if errors.Is(err, ErrStartLeft) || treeRefusal(err) || errors.As(err, new(*RefusedError)) {
		m.claim.RelaunchOwedAt, m.claim.LaunchFrom = time.Time{}, LaunchFrom{}
		return m.persist(ctx)
	}
	m.armBootRelaunch(err)
	return nil
}

// armBootRelaunch arms the retry of the boot's relaunch of a launch it released, which a claim
// queued with that relaunch owed waits for (Claim.OwedBootRelaunch, TimerBootRelaunch): at the
// probe interval, or at the window's end where a window after a refused claim write is open, since
// a relaunch inside it would write nothing (withheld). The claim stays queued while it waits, in
// memory as in the store, so what owns the relaunch is the mark the store holds, and the timer only
// says when to make it: a decision that launches or lets the claim go ends the mark, and the timer
// then finds nothing owed. Its callers are the end of a decision of that relaunch that left it
// unmade (endBootRelaunch) and the rebuild over a row that owes it (rebuild), and neither arms it
// before the boot has reconciled (Deps.BootReconciled): until then the boot alone relaunches it.
func (m *Machine) armBootRelaunch(err error) {
	if !m.bootReconciled() {
		return
	}
	wait := m.deps.Timeouts.Probe
	if until, waits := m.writesWait(); waits {
		wait = until.Sub(m.deps.Clock.Now())
	}
	m.log.Warn(bootRelaunchOwedLine, "wait", wait, "error", err)
	m.arm(TimerBootRelaunch, wait, "")
}

// bootRelaunchOwedLine is the line armBootRelaunch logs as it arms the boot's relaunch again.
const bootRelaunchOwedLine = "supervise: the boot's relaunch of a launch the previous daemon left is still owed; trying it again"

// bootRelaunchDue is the retry armBootRelaunch armed (TimerBootRelaunch): the boot's relaunch made
// again over the claim as the boot released it, where it is still owed (Claim.OwedBootRelaunch)
// and no launch of the machine's own waits on it (launchMet). Its decision is that relaunch's
// (Machine.bootRelaunching, which Handle marks before the head's settle), so its launch is judged as
// the boot's relaunch judges it (startLeftWhileParked) and it ends at endBootRelaunch too.
func bootRelaunchDue(m *Machine, ctx context.Context, _ Event) error {
	if !m.claim.OwedBootRelaunch() || m.launchMet() {
		return nil
	}
	return spawn(m, ctx, RequestSpawn{Claim: m.claim.Token, Unfinished: true})
}

// launchUnmade is whether err, the answer of a decision that was to launch the claim, left that
// launch unmade because the store did not answer: err holds a store call that got no answer
// (storeUnanswered), a claim write the rule owes or a read that failed, and the claim still stands
// in state, as the launch found it, with no process. An answer is no such failure — a claim write
// the store refused, which also leaves Machine.refusal for the rebuild that reads the row again,
// the tree's refusal, a start whose work its issue left, a refusal of the machine's own — and
// leaves the claim to its next start, even if the settle after that refusal failed its look read
// or task retirement. A decision the daemon's stop ended is not unmade either, although the stop
// cuts a store call short as a store that does not answer does: the next boot takes the claim up.
func (m *Machine) launchUnmade(ctx context.Context, err error, state ClaimState) bool {
	return errors.As(err, new(storeUnanswered)) && ctx.Err() == nil && m.refusal == nil &&
		!errors.Is(err, ErrStartLeft) && !treeRefusal(err) && !errors.As(err, new(*RefusedError)) &&
		m.claim.State == state && m.claim.Locator == nil
}

// treeRefusal is whether err is the tree's own refusal of a claim's admission or launch: its
// cleanup reserved, the claim's epoch stale, its lifecycle closed or absent.
func treeRefusal(err error) bool {
	return errors.Is(err, treelifecycle.ErrCleanupReserved) || errors.Is(err, treelifecycle.ErrEpochStale) ||
		errors.Is(err, treelifecycle.ErrLifecycleClosed) || errors.Is(err, treelifecycle.ErrLifecycleAbsent)
}

// checkLaunch is the lifecycle recheck every launch makes first: a claim whose tree cleanup is
// reserved, or whose bound epoch is no longer the open one, starts nothing and changes nothing, so
// a relaunch refused here charges no budget.
func (m *Machine) checkLaunch(ctx context.Context) error {
	return m.deps.Store.CheckLaunch(ctx, m.claim)
}

// relaunchRefused is a relaunch checkLaunch refused, relaunch the call that made it
// (relaunchAfterFailure, launchAfter, runWake) and so the one to try again, and kind the wake kind
// the refused launch waits under, which the retry records with it (relaunchLater): the lane's own
// kind for a launch of the stale-plugin lane, WakeLaunch for every other. A claim that records
// its process, or runs none — a spawn, a resume, a retry — is left as it was: the error goes back
// to whoever asked for it, and this arms nothing and starts nothing, and writes nothing but the end
// of the start it was owed (below).
//
// A claim that records its process is left stored working over it where a death or a
// displacement raised the relaunch, and nothing of its process is written to say so: this
// refusal is one of the windows Claim.ProcessGone is read for, and what that field is and
// what reads it is written there. It is no record this refusal makes, and none it clears —
// the report that raised the relaunch made it, and the next report of the same process, the
// one that raises the relaunch again, is what changes it.
//
// The credit of the refresh gate a machine may hold goes back at the end of the decision this
// refusal belongs to, which is where every credit of this lane goes back (endRefreshLane,
// dispatch://INFRA-2712 R1), unless a launch of the lane is still owed there (laneLaunchOwed).
// This is the refusal of every launch there is, wherever it came from — the launch path's own
// pre-check, the recheck the wake's turn makes and the relaunch a failure raises (launchAfter,
// runWake, relaunchAfterFailure) — and a refused launch raises no wake. So a refused launch of
// the stale-plugin lane keeps its credit only through the retry this arms, which records the
// lane's kind and owes the launch that credit was admitted on; a refusal that arms no retry, or
// that ends the claim's session, owes the lane nothing, and the credit goes back as the decision ends.
//
// No refresh wake can be waiting on the machine when this runs, and the refusal parks none, so
// the retry is the one thing the credit of a refused launch of this lane can be held for: a
// credit is taken over a claim that holds no wake at all (refreshPlugin's own guard), the turn of
// a parked wake takes it off the machine before anything is rechecked (wakeNow,
// runParkedLaunchNow), and no decision of this package raises a launch over one still waiting
// (endRefreshLane lists them).
//
// Why the retry such a refusal may arm carries the intent, and what holding the credit through
// it costs the gate, is where retryHolding and the gate state it (retryHolding, RefreshGate): the
// launch that retry makes then waits under the lane that raised it rather than under the launch
// kind every other launch takes (reserveWake, dispatch://INFRA-2712 R4). A retry armed here with
// the bare relaunch would park under `launch`, where the reader this kind exists for counts no
// refresh of a claim the lane is still working through, and where the machine holds no credit for
// it, so a relaunch of the lane would wait in the pacing outside the gate's bound
// (api.State.ClaimsToRefresh, laneLaunchOwed).
//
// Two roads reach this line with an intent on the machine, and each is a retry of this lane
// refused a second time: the retry a failed write of StateLaunching or an unanswered hold of the
// session armed (launchTries, relaunchAtProbe), and the retry the refused turn of this lane's own
// parked wake armed (runWake). Both put the intent back as they run and raise the same launch
// anew from the top, whose own lifecycle check is refused here (launchAfter, retryHolding).
//
// The other two callers hold no intent where they refuse, so the wrapping is inert for them.
// The wake's turn took the intent off the wake it was parked with and puts it back only past
// both steps, which is past this refusal, so that caller wraps the intent its own wake carried
// (runWake, holdPluginRelaunch). A relaunch after a launch failure is no relaunch of this lane
// at all: the charged road a stale registration takes raises none, and nothing else of that
// path does either (relaunchAfterFailure, staleRegistration).
//
// What one refused relaunch leaves behind is put right by the caller that left it, never here.
// The one such thing is the watch a park took off the process the relaunch was to replace, and
// it belongs to the launch the wake pacing held: that turn is where it is armed again (runWake,
// watchAgain). This is the refusal of every launch there is — launchAfter's own pre-check, a
// relaunch after a failure, a refused retry or resume over a claim that runs no process — and
// those launches park nothing, so arming a timer for one would arm what the fence has just
// fired.
//
// No plugin mark is touched here, by this refusal or by any other. A stale-plugin relaunch
// writes PluginRelaunchFor where its launch starts the process that replaces the stale one
// (launchNow, commitPluginRelaunch), so a refused relaunch has written none, and the mark the
// claim carries names the relaunch that did run — which is what the charged second stale
// registration in a row rests on (staleRegistration).
//
// A live claim that records none has already let its process go: a retirement's relaunch whose
// stop already ended the process (the registration deadline and a prompt retirement check before
// they stop, so the check failed while the stop waited out its grace), or a launch whose write
// failed, waiting (relaunchLater). A claim left there would have nothing watching or relaunching
// it. The tree's own refusal — a reserved cleanup, a stale epoch, a closed or an absent lifecycle —
// refuses the launch at every try, since nothing but an admission binds the claim to the open
// epoch. A stale epoch over a claim that holds a task of the open run's work is admitted at the
// open epoch for that task and launched (openRunTask, admitForOpenRun): a start of the reopened
// tree's run met the claim waiting and left that task on it (deliverLater), and nothing else brings
// the claim back. A workflow launch that owns its own work (StartWork.ownsWork) is not traded so:
// its stale epoch refuses it like any other. Every other tree refusal ends its session, kept, and
// leaves it queued (ended), the task of its phase retired: nothing launches it until a start of its
// role brings it back, the workflow's next one or the boot's start of the queued owners. Any other
// failure is not the tree's — a store that did not answer — and ends nothing: the relaunch waits
// (retryLaunchAtProbe), as a stop that fails does.
//
// A claim that keeps its process keeps it as it stands. Only the tree's own refusal ends the
// start it was owed: reserved cleanup, a stale epoch, a closed lifecycle or an absent lifecycle.
// That cancellation is written alone (persistSpentStart), so no restart restores its queue time
// for unrelated work. A store that did not answer leaves the start owed for the next report. Such a
// claim, and a claim that runs nothing, answers the check's failure as the store's that did not
// answer (storeUnanswered), and the tree's refusal as it is.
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
	// A workflow launch that owns its work cannot be traded for a different pending task; only an
	// unbound, automatic or legacy launch is re-admitted for the open run's task.
	if errors.Is(err, treelifecycle.ErrEpochStale) && (from.Origin != launchStarted || !m.claim.Start.ownsWork()) {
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
	m.log.Warn("supervise: the lifecycle check of the retired process's relaunch failed; trying it again at the probe interval", "error", err)
	return m.retryLaunchAtProbe(ctx, kind, from, relaunch, err)
}

// openRunTask is the work of the task the claim holds where that task is of the tree's open run,
// for a waiting launch whose bound epoch the tree has since closed and reopened (relaunchRefused):
// a task that hands the claim work no turn has taken, and that its send would deliver
// (pendingWorkHolds), whose kind has a fence that reads the record the reopened run moved on. A
// start of the open run is what puts such a task on a claim waiting to launch (deliverLater). A task
// of a phase is judged by its phase and run (stepStands). A task of no phase is judged by the fence
// of its kind: a retro of a run by whether that retro is still open (retroAfterCloseHolds), a
// retro's wake and a production check look by theirs (retroWakeHolds, lookHolds), and a root
// architect's task of a run by whether its run is the tree's run its architect runs on and the
// root has an architect to hear it (rootRunHolds). A task of an earlier run fails its fence, and a
// task no fence of a run judges, an operator's own among them, is left to the claim's next start.
//
// The work is the task's phase, run and plan task, its role (the claim's own where the task names
// none) and its entry (the delivery's, or for a level resume, whose delivery carries entry 0, its
// phase assignment's), and the task's agent: the admission records that agent as the session's and
// leaves the session of another agent behind (revive), as the open run's own start would have. The
// claim stores that role and entry with the automatic launch it admits (Claim.Start, the store's
// start fence under that launch's identity), so the launch gate holds the launch to that exact run
// (admitTry) and a later entry of the same task cannot stand in for it. A task of no phase brings no
// phase or run to its work, and the launch's judge passes over a start of none
// (startLeftWhileParked). The error is a fence's read, with nothing decided.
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
	role, entry := p.Role, p.Entry
	if role == "" {
		role = m.claim.Role
	}
	if entry == 0 {
		entry = p.PhaseAssignmentEntry
	}
	return StartWork{Phase: p.Phase, Generation: p.Generation, PlanTask: p.PlanTask, Agent: p.Agent,
		Fence: StartFence{Role: role, Entry: entry}}, true, nil
}

// rootTaskOfRun is whether d is a root architect's task of a run: it names no phase and a run, and
// the claim is its tree's root (asksRoot).
func (m *Machine) rootTaskOfRun(d Delivery) bool {
	return d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

// rootRunHolds is whether d, a root architect's task of a run (rootTaskOfRun), is of the tree's
// run its architect runs on, which a root's next change leaves, and the root has an architect to
// hear it, both read from one read of the root (Deps.RootRunHears), so a launch for it starts an
// architect of that run that is sent it. A task of an earlier run waits for the root's next start,
// which may supersede it (supersedes). The error is the read's.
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

// admitForOpenRun admits the claim at the tree's open epoch for start, the work of the task of the
// open run it holds (openRunTask), where its waiting launch met a stale epoch (stale), and makes
// the launch over it: the admission of the start that left the task, which met the claim waiting
// and so brought it back by no decision of its own. This is no old launch crossing the cleanup
// confirmation that closed the bound epoch (revive): it is made for work the open run's record
// holds, and through the admission, which binds the open epoch and is refused while the tree's
// cleanup is reserved, as that start's own would be. The run before is over for the claim, so the
// admission starts its budgets afresh, as the retry a start of a queued claim makes does (retry,
// internal/daemon's outbox): the deaths, refused prompts and failed launches of the closed run
// count against nothing in the run that reopened.
//
// The claim is put back to queued for the admission, which runs on a claim that runs nothing, and
// to launching once the admission has bound it, so the launch after it is judged as a waiting
// launch is: its lifecycle check's retry (relaunchRefused) and the judge of its start
// (startLeftWhileParked) own what follows. The admission's write ends the row's message mark, and
// memory takes the row's (revive). An admission that did not land leaves the claim as before,
// launching with its mark, which is what its row holds. One that waits — a store that did not
// answer, the clear of the session a forget asks, which waits for the Envoy listener to free the
// claim's role (mayForget, ErrForgetWaitsForRole), or the window after a refused claim write, which
// holds the admission back to its end (writesHeldUntil) — waits for the same relaunch at the probe
// interval, which meets the stale epoch again and admits the claim once nothing waits: no requester
// makes this admission again, since the machine raised it itself. One an answer refused ends the
// claim's session as a stale epoch otherwise does, the mark with it (ended): a closed or absent
// lifecycle, and a cleanup the tree reserved between the stale check and the admission, which is a
// wait to an ordinary start (wait.ErrWaiting) but here the tree's own refusal, whose close retires
// the claim. A claim write the store refused is left to its rebuild.
func (m *Machine) admitForOpenRun(ctx context.Context, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error, start StartWork, stale error) error {
	m.log.Info("supervise: the tree reopened at a later epoch while the claim's launch waited, and the claim holds a task of the open run; admitting it at the open epoch for that task",
		"error", stale, "delivery", m.claim.Pending.ID, "phase", string(start.Phase), "generation", start.Generation, "agent", string(start.Agent))
	admitted := false
	m.claim.State = StateQueued
	err := m.revive(ctx, "relaunch", false, nil, start, "", AutomaticLaunch(), func() {
		admitted = true
		m.claim.State = StateLaunching
		m.claim.Budgets, m.claim.PendingCause = Budgets{}, ""
	})
	if err == nil || admitted || m.relaunch != nil || m.refusal != nil {
		return err
	}
	if m.launchUnmade(ctx, err, StateQueued) || errors.Is(err, ErrForgetWaitsForRole) || m.windowWaits(err) {
		m.log.Warn("supervise: the admission at the open epoch waits; trying the relaunch again at the probe interval", "error", err)
		return m.retryLaunchAtProbe(ctx, kind, from, relaunch, err)
	}
	m.claim.State = StateLaunching
	return errors.Join(err, m.ended(ctx, daemonEnd, stopOwed))
}

// windowWaits is whether err is the wait of the window after a refused claim write (writesHeldUntil)
// while that window is open: a wait the tree's lifecycle did not answer (treeRefusal), met while
// the claim's writes are held.
func (m *Machine) windowWaits(err error) bool {
	_, waits := m.writesWait()
	return waits && errors.Is(err, wait.ErrWaiting) && !treeRefusal(err)
}

// retryLaunchAtProbe is the end of a launch a check before its start could not make — the
// lifecycle recheck (relaunchRefused), the admission at a reopened tree's open epoch that waits
// (admitForOpenRun), a read of the start's work or of the task the claim holds (startReadFailed) —
// over a claim with no process whose launch is the machine's to make, once its caller has written
// its own line: the launch is tried again at the probe interval with relaunch, recorded under kind,
// holding the intent the launch carried (retryHolding), and the claim is written launching
// (relaunchLater).
// It answers the decision that raised the launch err, with whatever that write answered.
func (m *Machine) retryLaunchAtProbe(ctx context.Context, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error, err error) error {
	m.relaunchLater(m.deps.Timeouts.Probe, kind, from, m.retryHolding(m.pluginRelaunch, relaunch))
	return errors.Join(err, m.persist(ctx))
}

// watchAgain arms again what watches the process the claim records, where that is not armed: the
// timers the claim's state calls for, which are the ones a restart reading this claim back from
// the store would arm for it (NewMachine), and the bound an outstanding prompt waits for its turn
// on. Its callers are a parked launch's turn that launches nothing — the lifecycle refusal it
// meets and a plugin refresh whose fact is gone (runWake) — and a report that finds the process
// running while a death's relaunch waits (dropOutlivedRelaunch), each over a claim that keeps its
// process with the launch that was to replace it gone: the park disarmed the boot interval, the
// registration deadline, the probe interval and the turn bound of that process (waitOnMachine),
// the claim keeps it and the wake is spent, so a booting process whose agent never registers
// would meet no deadline and an outstanding prompt would wait for its turn on nothing. The next
// paragraph gives the rule for each of an outstanding prompt's two states.
//
// A claim still coming up is watched by its boot interval and its registration deadline, a
// registered one by the deadline alone, and a claim whose agent is ready by neither: a live
// session is watched by the runtime's sweep (observe) and by its own connection, and the probe
// interval is an uncertain answer's retry rather than a watch of the claim's — the sweep asks
// again at its own pass. The turn bound goes with them for a prompt of the task outstanding with
// no turn started on it (Machine.outstanding), in either of its states: one Oh My Pi acknowledged
// (acked), or one held, whose frame the daemon wrote and whose reply did not come
// (keepHeldPrompt). It is armed for the same RPC wait that prompt was given, so one the agent never
// turned on still ends rather than waiting for ever: an acknowledged one is charged, and a held one
// is sent again under its id, charged nothing (noTurn). A process the daemon already found gone
// cannot start a turn (Machine.processGone), so the bound is not armed again over it: doing so
// would charge a prompt failure for a process that no longer exists.
//
// A timer already armed keeps the moment it already holds: the park takes only the four timers
// above, so whatever the claim still holds is a watch nothing of this launch disturbed, and
// arming again over it would hand the process a fresh boot interval and a fresh deadline at
// every refusal.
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

// waitingRelaunch is the relaunch relaunchLater left waiting (Machine.relaunch): retry is the
// call TimerRelaunch makes again, and kind the wake kind relaunchLater's caller recorded for the
// launch it retries, which is the stale-plugin lane's own for a retry of that lane's launch and
// WakeLaunch for every other. The two are one value so that one assignment sets both and one
// clears both, and neither is left standing without the other. kind is the caller's argument, not
// read off the intent retry restores, so the two agree only because each caller of relaunchLater
// passes that intent's kind (relaunchLater).
type waitingRelaunch struct {
	retry func(context.Context) error
	kind  WakeKind
	// until is the moment a launch held for its claim's failed launches may run
	// (waitOutLaunchFailures), which a retry a person or the controller asks puts the hold back
	// at where it launched nothing (retryHeldLaunch); the zero time for every other retry.
	until time.Time
}

// relaunchLater leaves a claim whose process is already let go waiting launching with no process,
// its task kept, and tries relaunch again after wait (TimerRelaunch, relaunchAgain): a relaunch
// whose lifecycle check the store did not answer (relaunchRefused), or a launch whose write failed
// or whose hold of the session the store did not answer (relaunchAtProbe), each at the probe
// interval, a start the session store could not answer or that waits for its pod's update
// round, each at its own minute (startWaitsForStore, startWaitsForPodRound), a row the rebuild
// after a refused claim write found naming a launch no process carries, at the probe interval
// (rebuild), a start a person, the controller or an architect asked in the window after a
// refused claim write, and an operator's retry that takes over a paced launch there, each at the
// window's end (revive, runDroppedLaunchForRetry), and a launch held
// for its claim's failed launches, at the moment the oldest of them is an hour old
// (waitOutLaunchFailures). Nothing else would relaunch such a claim before a restart, which takes
// it up from what the store last holds.
//
// kind is the wake kind of the launch relaunch retries, recorded with it. A retry of a launch of
// the stale-plugin lane is that lane's launch still owed, so the machine keeps the credit of the
// refresh gate that launch was admitted on until the retry is dropped, or runs and leaves nothing
// of that launch owed (laneLaunchOwed, endRefreshLane). Nothing here reads kind off relaunch, and
// the intent relaunch restores is what decides the kind the launch it retries parks under
// (retryHolding, reserveWake), so each caller must pass the kind of that intent: the kind it
// waits under (pluginIntent.waitsUnder), which is WakeLaunch for a relaunch that restores none. A
// caller that passed another would park a wake of the lane with its credit given back, or hold a
// credit for a launch that is not the lane's. These are the callers, and what each passes:
//
//   - relaunchRefused records the kind its own callers hand it: launchAfter and
//     relaunchAfterFailure read it off the machine's intent, which the retry relaunchRefused arms
//     restores, and runWake passes its wake's kind, read where that wake was made off the intent
//     the wake's retry restores (reserveWake, heldTryWake, retryHolding).
//   - startReadFailed, a judge of a start's work whose read failed (startLeftWhileParked), records
//     the kind its caller hands it: launchAfter's, read off the machine's intent
//     (pluginIntent.waitsUnder); runWake's and podStartDue's, their wake's kind, read where that
//     wake was made as above (podStartDue's wake is always heldTryWake's, whose retry,
//     launchFromTop, restores the intent); and launchTries', the intent of the try's launch, which
//     its retry (launchFromTop) restores.
//   - relaunchAtProbe reads it off the intent of the try's launch, the one its retry restores
//     (launchFromTop).
//   - startWaitsForStore, startWaitsForPodRound and waitOutLaunchFailures pass WakeLaunch whatever
//     launch they retry, and their retries restore no intent: each waits on a fault outside the
//     daemon, on a pod's round or on the hour of a claim's failed launches, which can take hours or
//     takes one, and a credit held that long would stop the lane.
//   - rebuild passes WakeLaunch: it has given back the plugin intent with everything else the
//     refused decision held (giveBackHeld).
//   - revive, for a start asked in the window, reads it off the machine's intent, which its retry
//     restores (retryHolding).
//   - runDroppedLaunchForRetry, for a takeover in the window, passes its dropped wake's kind, read
//     where that wake was made off the intent the wake's run restores (runWake).
func (m *Machine) relaunchLater(wait time.Duration, kind WakeKind, from LaunchFrom, relaunch func(context.Context) error) {
	m.claim.State, m.claim.LaunchFrom = StateLaunching, from
	m.relaunch = &waitingRelaunch{retry: relaunch, kind: kind}
	m.arm(TimerRelaunch, wait, "")
}

// relaunchAgain is the relaunch relaunchLater left waiting (TimerRelaunch): it is tried again as
// it was first made, charged as that call charges it. The retry is taken off the machine first, so
// the end of this decision holds the credit of a launch of the stale-plugin lane only for what
// this retry leaves owed: the wake its launch leaves on the machine, in the pacing or held by a
// gate, or a retry of its own (laneLaunchOwed).
func relaunchAgain(m *Machine, ctx context.Context, _ Event) error {
	relaunch := m.relaunch
	m.relaunch = nil
	return relaunch.retry(ctx)
}

// RunsNothing is whether the claim is in a state with no process of its own (RunsNothingStates):
// only such a claim may move to another tree.
func (c Claim) RunsNothing() bool { return RunsNothingState(c.State) }

// Gone is whether the claim is failed (GoneStates): its process has been let go, and a
// plain start does not launch it.
func (c Claim) Gone() bool { return IsGone(c.State) }

// Retree re-points a claim to tree, the tree its issue belongs to now: a child of a closed tree
// re-admitted as a root of its own keeps its roles' claims, which still name the tree it left. The
// claim drops its old tree's epoch, so its next start binds the new tree's lifecycle and launches
// in the new tree's resources, and keeps its session: the session is the issue's, on the host under
// tmux, and under a sandbox in the runtime's session database (runtime.kubernetes.session_store
// postgres), which every tree's pods read, so it resumes in the new tree while the old tree
// lingers, whatever the old tree's cleanup takes. Only a claim that runs nothing is re-pointed; one
// whose process still runs in the old tree is a wait (wait.ErrWaiting): the new tree's start
// ends its session first, keeping the session, and waits for that end to land (the daemon's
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

// standingKey is the context key Standing puts a request's standing under.
type standingKey struct{}

// standing is a request's reading of the record (Standing), and whether its first act passed it.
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
// so a move after that act cannot leave the request half done. For an end of the claim's session
// that cancels a start in flight (RequestEnd), the check at the cancel commits the request before
// it takes the lock (handle, startCancelled). If the end cancels no start, it checks again under
// the lock.
func Standing(ctx context.Context, stands func(context.Context) (bool, error)) context.Context {
	return context.WithValue(ctx, standingKey{}, &standing{stands: stands})
}

// judgeStanding judges the standing ctx carries for an act on the claim token (Standing), and
// answers nil for a ctx that carries none. pass is whether this judgment is one under a machine's
// lock, which commits the request once it holds.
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

// startCancelled passes the standing ctx carries (Standing): its request's end cancelled a start
// in flight on a judgment that held, so later acts do not check the standing again.
func startCancelled(ctx context.Context) {
	if s, ok := ctx.Value(standingKey{}).(*standing); ok {
		s.mu.Lock()
		s.passed = true
		s.mu.Unlock()
	}
}
