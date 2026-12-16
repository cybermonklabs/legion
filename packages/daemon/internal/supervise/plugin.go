package supervise

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// PodUpdateContract is the daemon contract that introduced ready_for_update (api/version.go's
// 46), the op a worker answers the update round over its pod with. A claim whose registration
// declared a contract below it has no op to answer that round's ask with: the op list is a
// closed enum compiled into the plugin, and a Claude Code role's plugin is its image's own,
// never installed. Such a claim is asked all the same, on its role's own Envoy topic
// (internal/daemon's openPodUpdate), and the round over it ends at its bound whether or not it
// answers, so its pod is replaced like any other. The end of a turn is no answer, at any
// contract: an ask an older daemon queued as a task is answered with the op or not at all.
//
// The stale-plugin lane reads it no longer. That lane asks its worker nothing: a stale claim is
// relaunched onto this daemon's plugin at one paced wake (refreshPlugin, relaunchStale), which
// keeps the pod and the disk, so what op a claim's plugin holds decides nothing there. What a
// claim can answer is the pod round's question alone, and the one reader left makes a decision
// of its own: internal/api serves a caller in a pod whose claims record a contract below this
// one the state without the two update-round keys that contract added (stateFor,
// withoutUpdateRounds).
//
// It lives here rather than beside DaemonAPIVersion because internal/api imports this package.
// internal/api's own test pins it to the contract that brought the op, so an edit of this
// constant alone cannot move it; a merge that renumbers this change moves that test's literal
// and api/version.go's entry with it, which names this constant. Behind is the dangerous
// direction: at 45, with the op at 46, a pod of the released plugin is served the two keys its
// strict schema refuses and reads no state at all.
const PodUpdateContract = 46

// refreshPlugin is the claim's process found on a plugin contract this daemon no longer serves
// (ServesPlugin), by the daemon's pass (StalePlugin, refreshStalePlugins in internal/daemon) or by
// the end of a turn whose relaunch was held for it (afterTurn). It re-checks the comparison before
// doing anything, because a registration may have recorded a contract this daemon serves since
// the post was made; such a claim is left alone.
//
// The lane has one act, and it asks the claim's worker nothing: the process is replaced onto this
// daemon's plugin (relaunchStale), which keeps the pod and the disk under every runtime, so a
// worker loses only what its turn in flight has not pushed. That turn is not cut: a worker in one
// is left running, and its relaunch is held for the turn's end (holdStaleRelaunch), which runs it
// back through here with the claim idle (afterTurn). It is held only where the lane relaunches the
// claim without a task (RelaunchesWithoutATask): the project controller's turn, a turn in flight
// at this daemon's start, or a task's turn. A post that reaches any other claim in a turn a
// message or a catch-up started after the start holds nothing, and that claim moves to the
// current plugin at its next task (sendPending, StaleTask). A suspension held for that same turn
// runs at its end instead of the relaunch (turnEnded), and stops the process this lane would have
// replaced.
//
// A claim whose process holds no capability is decided nothing (HoldsCapability): a suspended, a
// failed, a launching or a queued claim has no process to replace, and the one its next launch
// starts speaks this daemon's contract by itself. A claim that already holds a wake of any kind is
// decided nothing either: that wake is a launch of this same claim, which brings its process up on
// this daemon's plugin, and a relaunch raised over it would take a second place in the pacing.
//
// The project controller's own claim is relaunched where the lane finds it out of a turn, and at
// the end of a turn it is in, so the relaunch cuts no turn of the controller's. Its wake is exempt
// from the pacing (reserveWake). Every other relaunch this raises waits under the lane's own wake
// kind (WakePluginRefresh), paced where a rate is set.
//
// Nothing here is charged: the process did nothing wrong, it predates this daemon's plugin. A
// registration that still speaks the old contract after the relaunch is staleRegistration's, which
// charges it. relaunchStale can refuse the relaunch it starts (a tree lifecycle cleanup already
// reserved, a moved epoch, a transient store error), and a refused attempt changes nothing: the
// next post or turn's end decides the claim again.
func (m *Machine) refreshPlugin(ctx context.Context, trigger string) error {
	if m.servesPlugin(m.claim.PluginContract) {
		return nil
	}
	if m.wake != nil {
		return nil
	}
	if !HoldsCapability(m.claim.State) {
		return nil
	}
	if m.claim.State == StateWorking {
		c := m.claim
		c.Compacting = m.compacting != nil
		if RelaunchesWithoutATask(c, m.deps.Started) {
			m.holdStaleRelaunch(trigger)
		}
		return nil
	}
	return m.relaunchStale(ctx, WakePluginRefresh, trigger)
}

// ServesPlugin is whether a daemon whose plugin contract is daemon and whose serving floor is
// floor serves a process on plugin contract contract as it is: at or above the floor, the oldest
// contract that daemon still serves, and not above its own, which it cannot know the shape of.
// One new contract entry moves daemon and not floor, so it makes no process stale; a release that
// stops serving an older plugin raises the floor. Every stale-plugin rule asks it, of this
// package and of internal/api and internal/daemon alike.
func ServesPlugin(contract, floor, daemon int) bool {
	return contract >= floor && contract <= daemon
}

// servesPlugin is ServesPlugin over the contract and the floor this machine's daemon holds.
func (m *Machine) servesPlugin(contract int) bool {
	return ServesPlugin(contract, m.deps.PluginFloor, m.deps.PluginContract)
}

// holdStaleRelaunch leaves the relaunch waiting for the agent's turn to end (turnEnded), which
// re-decides it through refreshPlugin as it stands then: the claim is idle, so the relaunch runs,
// and a registration that recorded this daemon's contract meanwhile leaves it alone, as does a
// suspension held for that same turn, which the turn's end runs first. trigger is the pass that
// found the claim, carried so the line the relaunch logs names it. A sweep finds the same claim
// every tick while its turn runs, so only the first of them logs; the rest replace the trigger
// and say nothing.
func (m *Machine) holdStaleRelaunch(trigger string) {
	if m.staleRelaunch == nil {
		m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end",
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
			"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	}
	m.staleRelaunch = &trigger
}

// relaunchStale replaces the claim's process now, onto this daemon's plugin: the one act of the
// stale-plugin lane, for a claim no turn is running on. Its callers are refreshPlugin, for the
// controller out of a turn and for a claim whose turn has just ended; relaunchForStaleTask, for
// an idle or ready claim a task is waiting for; and staleRegistration, whose own registration is
// refused in the same decision. trigger names what found the claim ("boot", "sweep", "task",
// "registration"), for the line it logs.
//
// kind is the wake kind the launch waits under: WakePluginRefresh for the lane's turn-end and
// controller relaunches, and WakeLaunch for the relaunch of a task or a registration, which is
// one claim's own launch. It is carried on the relaunch's intent rather than passed down the
// launch path, because the launch path is every launch's (relaunchMarked, markPluginRelaunch,
// reserveWake).
//
// The relaunch marks the claim where its launch starts the process that replaces the stale one
// (relaunchMarked, launchNow), which is what keeps the registration that follows a relaunch that
// ran from being relaunched again for free (staleRegistration). A registration of the old
// process that arrives while that launch still waits its turn meets no mark of this relaunch;
// staleRegistration's own guard answers it (launchWaits).
func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	if m.held == nil {
		if err := m.checkLaunch(ctx); err != nil {
			// The relaunch reserves nothing: this return is as far as it gets, and the claim's
			// next post, turn's end or task raises it again.
			return err
		}
	}
	m.log.Warn("supervise: the process speaks another plugin contract; relaunching it onto the current plugin",
		"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
		"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	return m.relaunchMarked(ctx, kind, "the process on another plugin contract is replaced mid-turn")
}

// relaunchMarked is the stale-plugin relaunch itself, which its one caller has logged what it
// found before it runs (relaunchStale): the claim's process is replaced (replaceProcess), and the
// launch that replaces it is recorded as the stale-plugin relaunch it is, so that the process it
// starts carries the mark of this daemon's contract and its wake waits under the lane's own kind
// (markPluginRelaunch, launchNow, reserveWake). kind is the lane that raised it, which
// relaunchStale states; interruption is the sentence the turn this cuts off is recovered with
// (interrupted).
//
// The invariant the mark carries is that it names a relaunch whose launch has run, which is what
// lets staleRegistration read a registration that still differs after it as the second stale one
// in a row and charge the claim toward failed. That is why nothing of the claim is written here.
// This call can end with no launch at all — the take-back the replacement makes first can fail
// (interrupted), the lifecycle recheck every launch makes can refuse it (launchAfter's
// checkLaunch), and a held suspension ends it in a suspension instead (endHeld) — and the launch
// it does raise can wait tens of minutes for its turn in the wake pacing and be abandoned at
// that turn (reserveWake, runWake). Each of those leaves the claim's process where it was, or
// suspended, with nothing relaunched and the mark exactly as it found it, and the claim's next
// post, turn's end or task raises the relaunch again (refreshPlugin, sendPending).
// The mark costs no write of its own either: the launch that commits it writes the claim as it
// starts (commitPluginRelaunch, launchTries).
//
// The intent names one launch and no other: a later launch of this machine, raised by something
// else, marks nothing for this relaunch. The launch that took it holds it by then — the gate
// takes it onto the wake it parks, and launchNow consumes it where no gate held it
// (takePluginRelaunch) — and an intent no launch took is dropped where every decision ends, so
// this function drops none of its own (dropPluginIntent).
//
// One relaunch ends with no mark: the one a held suspension ends in a suspension (endHeld). The
// resume of that claim raises a launch of its own from the top, where the operator or the rule
// asks for it (revive, launchAfter), rather than carrying this one on, and it can come hours
// later or after a restart, which no intent of this machine outlives. So that claim comes back
// unmarked, and a resumed process that still speaks another contract is relaunched once more
// uncharged. That is one relaunch, not a loop: the relaunch that follows marks the claim where
// it starts its process, and the registration after it is the second in a row.
//
// The launch it raises lets the stale process go as one that ran an older plugin
// (endStalePlugin), and records what that process ended where it lets it go: here, or at the
// turn of the wake the pacing parks it on, which is when a process the park left running is let
// go (launchNow, runWake, letGo). That process still runs and nothing else asks it to stop, so
// the launch stops it once it is written, before its start waits it out (stopsFirst,
// launchTries): a start left to wait for it would wait the runtime's whole stop grace and fail as
// a charged launch failure, where this relaunch charges nothing.
func (m *Machine) relaunchMarked(ctx context.Context, kind WakeKind, interruption string) error {
	m.markPluginRelaunch(kind)
	_, err := m.replaceProcess(ctx, interruption, ordinaryEnd, endStalePlugin)
	return err
}

// pluginIntent is one stale-plugin relaunch as the machine carries it between the decision that
// raised it and the launch that runs it: the contract the relaunch is made for, which that
// launch writes to PluginRelaunchFor as it starts the process replacing the stale one
// (commitPluginRelaunch), and the wake kind that launch is reserved under, which is the lane
// that raised it (relaunchStale, reserveWake). That kind is also the one a held try of the launch
// waits under, and the one the retries relaunchAtProbe and relaunchRefused arm wait under, since
// each restores the intent where it runs (waitsUnder, retryHolding). The retries of a start that
// waits for the session store or for its pod's update round are the exception: they restore no
// intent, so they wait under the launch kind (startWaitsForStore, startWaitsForPodRound).
//
// The two are one value rather than two fields of the machine because they are one fact — this
// launch is a stale-plugin relaunch of this lane, for this contract — and because they travel
// the same road together: both are taken onto the wake the gate parks, handed back at its turn
// and dropped with a relaunch that is abandoned (wake.pluginMark, holdPluginRelaunch). Two
// fields could be left half-set by a path that remembered one of them, and a launch half-marked
// is either a refresh the daemon's state reports as ordinary work or a mark naming no contract.
type pluginIntent struct {
	contract int
	kind     WakeKind
}

// waitsUnder is the wake kind the launch this intent names waits under: the kind of the lane that
// raised it (relaunchStale), and WakeLaunch for a nil intent, which is every launch no
// stale-plugin relaunch raised. It is the one read of that kind: by the wake gate (reserveWake)
// and by a try a gate holds (heldTryWake). A retry waits under it because its closure restores
// the intent where it runs (retryHolding).
func (i *pluginIntent) waitsUnder() WakeKind {
	if i == nil {
		return WakeLaunch
	}
	return i.kind
}

// markPluginRelaunch records that the launch this decision is raising is a stale-plugin relaunch
// for this daemon's contract, waiting under kind. It writes nothing of the claim:
// PluginRelaunchFor is written where that launch starts the process the stale one is replaced
// with (launchNow, commitPluginRelaunch), so the mark names a relaunch that has run rather than
// one that was decided. That is what leaves nothing to put back when a relaunch is abandoned —
// by a refusal at its turn, by a take-back the store refused, by a suspension that ended it, or
// by a second relaunch raised over the wake it parked.
func (m *Machine) markPluginRelaunch(kind WakeKind) {
	m.pluginRelaunch = &pluginIntent{contract: m.deps.PluginContract, kind: kind}
}

// takePluginRelaunch hands the intent on and leaves the machine none, so that exactly one launch
// can commit one relaunch's mark: the wake gate takes it onto the wake it parks (reserveWake),
// and the launch commits it as it starts (commitPluginRelaunch). It answers nil for every launch
// no stale-plugin relaunch raised. The gate reads the kind off the intent before this, without
// taking it, since a launch that runs where it is raised leaves the intent standing for launchNow
// to consume.
func (m *Machine) takePluginRelaunch() *pluginIntent {
	intent := m.pluginRelaunch
	m.pluginRelaunch = nil
	return intent
}

// holdPluginRelaunch puts the intent a parked wake carries back on the machine, for the launch
// that turn is about to run to commit (runWake, commitPluginRelaunch). intent is nil for every
// wake no stale-plugin relaunch raised, and the machine is then left holding none, which is what
// it held before the turn.
func (m *Machine) holdPluginRelaunch(intent *pluginIntent) {
	m.pluginRelaunch = intent
}

// dropPluginIntent drops the intent no launch of this decision took, at the line every decision
// of a machine ends on (Machine.unlock): the intent names one launch and no other, so a later
// launch raised by something else marks nothing for it, and a retry that still owes one carries
// it in its own closure (retryHolding).
func (m *Machine) dropPluginIntent() {
	m.pluginRelaunch = nil
}

// commitPluginRelaunch writes the mark of the stale-plugin relaunch whose launch is starting now:
// PluginRelaunchFor names the contract that relaunch was made for, which is what lets
// staleRegistration read the next registration that still differs as the second stale one in a
// row and charge it toward failed. Its one caller is launchNow, before the write that records the
// launch, so the mark reaches the store with that write, which comes before the runtime starts
// the process: a restart between the two, or a start the runtime refuses, can leave a mark whose
// launch was recorded but whose process never ran. It writes nothing for a launch no stale-plugin
// relaunch raised. The intent's other half, the kind, is written nowhere of the claim: the gate
// this launch passed read it (reserveWake), and the launch's own copy of the intent gives it to a
// try a gate holds and to a retry the launch arms (launchTry.intent, heldTryWake,
// relaunchAtProbe).
func (m *Machine) commitPluginRelaunch() {
	if intent := m.takePluginRelaunch(); intent != nil {
		m.claim.PluginRelaunchFor = intent.contract
	}
}

// refreshStalePlugin is the StalePlugin event's row, for the four states a claim's relaunched
// process can run in: the event's own Trigger (boot or sweep) names the pass that posted it
// (refreshPlugin).
func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	return m.refreshPlugin(ctx, ev.(StalePlugin).Trigger)
}

// raiseStaleTaskRelaunchFor raises the claim's relaunch onto the current plugin for the pending
// delivery p, in place of sending it (raiseStaleTaskRelaunch), where p is a task and a relaunch
// replaces the claim's stale process (relaunchReplacesStalePlugin), and answers whether it did.
// The daemon's own delivery of a relaunch's record raises nothing (relaunchTask): it is the record,
// which the stale process can take as any process can. sendPending asks it of a ready or idle
// claim alone.
func (m *Machine) raiseStaleTaskRelaunchFor(ctx context.Context, p Delivery) bool {
	if relaunchTask(p.ID) || !m.relaunchReplacesStalePlugin(ctx) {
		return false
	}
	m.raiseStaleTaskRelaunch()
	return true
}

// raiseStaleTaskRelaunchUnheard is sendPending's stale-task relaunch for a claim whose process's
// shim has not said hello: the relaunch replaces that process, so it needs no connection to it. It
// decides p first as the connected path does (pendingKept): a task a drop takes, or one left with
// nothing to say, raises nothing and waits for the hello, whose send drops it. So does a task
// under a session the claim does not hold (sessionHeld), and a root architect's task of a run
// (asksRoot), whose root's hearing and narrowing the connected path reads. A kept task raises the
// relaunch, and the question a restart left, whether the old agent already holds the task
// (askFirst), goes with the process the relaunch lets go.
func (m *Machine) raiseStaleTaskRelaunchUnheard(ctx context.Context, p Delivery) (bool, error) {
	if relaunchTask(p.ID) || m.asksRoot(p) || !m.relaunchReplacesStalePlugin(ctx) {
		return false, nil
	}
	drop, says, err := m.pendingKept(ctx, p)
	if err != nil || drop != keepsTask || !says {
		return false, err
	}
	if !m.sessionHeld(ctx, p) {
		return false, nil
	}
	m.askFirst = false
	m.raiseStaleTaskRelaunch()
	return true, nil
}

// raiseStaleTaskRelaunch posts StaleTask to this machine, on a goroutine of its own, as
// raiseReviewRelaunch posts ReviewHeadMoved: the relaunch is decided by the table under the lock
// the caller is about to give up, and is counted with the sends Wait waits for. sendPending raises
// it for a task waiting for a ready or idle claim whose plugin is stale, in place of the send. A
// relaunch already raised and not yet decided raises none.
func (m *Machine) raiseStaleTaskRelaunch() {
	if m.staleTaskRaising {
		return
	}
	m.staleTaskRaising = true
	ev := StaleTask{Claim: m.claim.Token, Generation: m.claim.Generation}
	m.goroutines++
	go func() {
		if err := m.Handle(m.worker(), ev); errors.Is(err, wait.ErrWaiting) {
			m.log.Info("supervise: the relaunch a task raised for a process on another plugin contract waits", "error", err)
		} else if err != nil {
			m.log.Error("supervise: the relaunch a task raised for a process on another plugin contract", "error", err)
		}
		m.mu.Lock()
		m.goroutines--
		m.idle.Broadcast()
		m.mu.Unlock()
	}()
}

// relaunchForStaleTask is StaleTask's row: a ready or idle claim whose plugin is stale, holding a
// task, is relaunched onto the current plugin under the launch kind (relaunchStale, trigger
// "task"), as one claim's own launch rather than the lane's work through a fleet. The task stays
// pending: the wait the launch takes holds it (launchWaits), and the new process's ready sends it
// with the relaunch's record in front, in one prompt (finishReady, sendPending). It decides
// nothing where what the send found has changed since: a launch since, a held suspension, a launch
// already waiting, a process reported gone, a pause, a send in flight, no task waiting, or a
// plugin no longer stale.
func relaunchForStaleTask(m *Machine, ctx context.Context, ev Event) error {
	p := m.claim.Pending
	if ev.(StaleTask).Generation != m.claim.Generation || m.held != nil || m.launchWaits() || m.processGone ||
		m.send != nil || p == nil || !p.ConfirmedAt.IsZero() || relaunchTask(p.ID) || !m.relaunchReplacesStalePlugin(ctx) {
		return nil
	}
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	return m.relaunchStale(ctx, WakeLaunch, "task")
}

// refreshOverturned is the fact a stale-plugin relaunch was raised for, read again at its wake's
// own turn: a relaunch the pacing holds can wait tens of minutes, and what made the claim stale
// can be gone by then. It reads every wake that carries a stale-plugin relaunch (wake.pluginMark):
// the turn-end relaunch, a task's and a registration's. Two things end it. The claim's recorded
// plugin contract is one this daemon serves (ServesPlugin): a registration landed inside the
// wait, so there is nothing left to replace. Or the claim has started a turn: a relaunch now would
// cut it. That claim keeps its turn and moves to the current plugin at its next task, or, with a
// task pending, when that turn ends (sendPending, StaleTask); the daemon's pass does not post it,
// since that turn began after this daemon started and carries no confirmed task
// (RelaunchesWithoutATask).
//
// Its one caller is runWake, ahead of the launch's own lifecycle recheck and the turn take-back
// (StartsProcess), which is the only order in which the claim still holds what those two would
// spend.
func (m *Machine) refreshOverturned() bool {
	return m.servesPlugin(m.claim.PluginContract) || m.claim.State == StateWorking
}

// staleRegistration is what register and reregister run once they have recorded the plugin
// contract the request declared, whatever it is: a registration on a contract this daemon does
// not serve (ServesPlugin) is relaunched onto the current one, and the registration itself is
// refused with the sentence that tells the plugin why (claim.StalePluginRegistration) — the agent
// that just registered is not the one the relaunch starts, and pi-legion exits on the 4xx, so its
// own log then says why. The sentence also says that a session below the floor that does not
// register again is served until the daemon's next task to it, which relaunches it (sendPending,
// StaleTask). The refusal is settled before the relaunch runs, and goes out then to a caller that
// waits for an answer settled early, and the relaunch waits, bounded, for that caller to have
// written it out (answerEarly, Machine.HandleAnswering): the relaunch stops the process the agent
// runs in before it starts the replacement (stopsFirst), so an agent refused only once the
// decision ended would be stopped mid-request and never read why. An error the relaunch meets
// after that is still the decision's answer, which such a caller logs as the decision's end
// (internal/api's registration). The relaunch is charged only when it is the second relaunch in a
// row still to find the daemon's contract: the claim remembers, in PluginRelaunchFor, the contract
// its last relaunch was made for, so a registration that still differs while PluginRelaunchFor
// already names this daemon's contract means the plugin or the image the relaunch put the process
// on is itself behind this daemon, and relaunching it again for free would loop;
// relaunchAfterFailure charges it instead and ends it in a worker-died once the launch budget runs
// out. Every other stale registration — PluginRelaunchFor unset, or made for a contract this daemon
// has since moved past — is relaunchStale's uncharged relaunch. This path asks the worker nothing,
// as the lane's own pass asks nothing (refreshPlugin): the agent that just registered is refused
// and its process exits on that refusal, so a question put to it here would wait for an answer no
// running turn could give.
//
// A registration on a contract this daemon serves ends a plugin round left over the claim
// (endCurrentPluginRound): no daemon on this release opens one, and the claim of a round an
// earlier daemon opened needs no replacement, since the process that registered speaks this
// daemon's plugin. Leaving the round open would hold the claim's next task behind it until a
// sweep ended it.
//
// A daemon with nothing to relaunch onto (PluginRelaunchable false, LEGION-164's degraded
// Kubernetes mode) relaunches nothing and refuses nothing: the registration stands, accepted, and
// one Error line records the gap for the operator to close with runtime.kubernetes.plugins.
//
// A registration no relaunch can take past the daemon's contract is accepted and charged
// nothing, exactly as that one is: a claim whose launch installs no plugin (Deps.NoPluginInstall
// — a Claude Code role's plugin is its pod image's own claude-envoy), whatever contract it
// records. Relaunching it would keep the pod, bring the same plugin back, and land here again
// with PluginRelaunchFor already naming this daemon, which is the charged path: the claim would
// walk its launch budget down to failed for a plugin no launch of this deployment can change.
// The contract it records decides nothing here — a claim at this release's own contract is as
// unreachable by an install as one below it, and the next bump would walk exactly that claim to
// failed — so the rule is the install alone.
//
// What replaces such a claim's plugin is a new image, which the pod its issue gets after its idle
// release carries: a pod on an older image opens no update round and keeps working, so the claim is
// served on the contract it speaks until then (internal/daemon's refreshStalePlugins, which posts
// no relaunch for it either, and RelaunchReplacesStalePlugin, which no relaunch of it satisfies).
//
// A read of whether the claim's launch installs a plugin that fails decides nothing here: the
// registration stands, accepted and charged nothing, and one Warn line names the read's error,
// never a cause it did not establish. A read that fails because ctx ended, the daemon stopping,
// says nothing of the store, and no line is written for it. The next registration or task reads
// the claim again, as does a sweep that finds it eligible to relaunch without a task
// (RelaunchesWithoutATask).
//
// A registration that arrives while a launch the pacing holds waits over the process it comes
// from relaunches nothing and is charged nothing. PluginRelaunchFor is written where the
// relaunch starts the process that replaces the stale one (launchNow, commitPluginRelaunch),
// never where that relaunch is decided, so a relaunch the pacing holds over the live old
// process for tens of minutes (reserveWake, waitOnMachine) has marked nothing yet, and the charged
// branch below reads a mark that names a relaunch that did run. What the guard adds is the rest
// of the answer: without it a process that reconnects and re-registers on the old contract
// inside that wait would be relaunched here, which raises a second relaunch over the one still
// waiting, replaces its wake and takes a second place at the back of the pacing's queue for the
// launch that wake was already going to make (reserveWake). The same guard keeps a claim already
// marked by a relaunch that ran from being charged twice: when that relaunch's process registers
// stale, the charged relaunch parks a wake with the mark still set, and a re-registration of that
// process inside the wait would otherwise meet the mark and be charged a second launch failure for
// the one registration the claim was already charged for. The registration is still refused, as
// every stale one is, so the agent exits rather than take work on a contract this daemon does not
// speak, and the launch's turn replaces its process (wakeNow). It is the guard judge makes of
// every observation of that same process, for the one report that reaches a decision of its own
// instead. The guard reads whether a wake that starts a process waits, whichever lane parked it
// (launchWaits, StartsProcess): the refresh lane's relaunch of this same claim is exactly the
// launch this registration must not raise a second one over.
//
// The relaunch this path raises keeps the launch kind, as a task's does (relaunchForStaleTask),
// where the lane's turn-end and controller relaunches carry one of their own (WakePluginRefresh,
// refreshPlugin): it is this claim's own launch, answering the registration in front of it. The
// charged path beside it raises no stale-plugin intent at all, so its launch takes the kind every
// launch takes (relaunchAfterFailure, launchAfter). Both let the stale process go as one that ran
// an older plugin (endStalePlugin), which is what their launch records of what it ended.
func (m *Machine) staleRegistration(ctx context.Context, got int) error {
	if m.servesPlugin(got) {
		return m.endCurrentPluginRound(ctx)
	}
	reading, cancel := m.bounded(ctx)
	installs, err := InstallsPlugin(reading, m.claim, m.deps.NoPluginInstall)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.log.Warn("supervise: a registration on another plugin contract stands unjudged: the read of whether this claim's launch installs a plugin failed",
				"pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "error", err)
		}
		return nil
	}
	if !installs {
		m.log.Warn("supervise: this claim's launch installs no plugin, so no relaunch can move its contract; the registration stands, and a new image reaches the issue when its pod is next made",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	if !m.deps.PluginRelaunchable {
		m.log.Error(NoPluginSourceMessage,
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	refusal := claim.StalePluginRegistration(got, m.deps.PluginContract)
	if m.launchWaits() {
		m.log.Info("supervise: a registration on another plugin contract reached a claim whose relaunch waits its turn; that turn replaces this process and nothing is relaunched or charged here",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "due", m.wake.due())
		return refusal
	}
	m.answerEarly(ctx, refusal)
	// Which registration is a failure is this site's guard, and no outcome question: a relaunch
	// onto the daemon's own contract already ran for this claim, so the process it started came
	// back stale and names OutcomeStalePlugin, which the policy charges to the launch budget. Any
	// other stale registration is no failure of the claim's — its process predates the relaunch
	// that will move it — and is the lane's uncharged relaunch (relaunchStale).
	if m.claim.PluginRelaunchFor == m.deps.PluginContract {
		err = m.relaunchAfterFailure(ctx, runtime.OutcomeStalePlugin, endStalePlugin, nil)
	} else {
		err = m.relaunchStale(ctx, WakeLaunch, "registration")
	}
	if err != nil {
		return err
	}
	return refusal
}

// RelaunchReplacesStalePlugin is whether a relaunch onto the plugin of a daemon speaking
// daemonContract, serving from floor (ServesPlugin), can and should replace the process of the
// claim c, held in one place because two packages decide by it. pluginRelaunchable is whether
// that daemon can relaunch onto a plugin at all (Deps.PluginRelaunchable,
// api.Options.PluginRelaunchable) and noPluginInstall whether this claim's own launch installs one
// (Deps.NoPluginInstall, api.Options.NoPluginInstall); nil is every launch installing a plugin,
// which is what a tmux daemon and a harness that builds neither hold.
//
// The terms are four: the recorded contract is one this daemon does not serve; the claim is in no
// update round, whose whole point is that the daemon serves the claim on its contract of before
// the round until the round ends; the daemon can relaunch onto a plugin; and the claim's launch
// installs one. A claim whose launch installs no plugin — a Claude Code role's in a pod, whose
// plugin is the image's own claude-envoy — never holds this, at any contract, because nothing but
// a new image moves that plugin; and on a daemon that can relaunch onto no plugin no claim does,
// since no relaunch is coming for any of them.
//
// The machine relaunches a ready or idle claim where this holds when a task waits for it, in place
// of the send (relaunchReplacesStalePlugin, sendPending, StaleTask). internal/api refuses the
// claim's own `legion` calls where this holds only while that relaunch is under way, and the
// daemon-launched controller's where it holds and the controller is in no turn, since the daemon
// relaunches a controller out of a turn where its pass finds it (api's staleClaim and
// staleController).
//
// The cheap terms are asked first, and noPluginInstall only of a claim they find stale, with ctx:
// under Kubernetes a role of the issue's plan can change whether its launch installs a plugin,
// so the answer may need a read of the daemon's store. A failed read establishes no fact of the
// claim, so callers log it and decide no relaunch or refusal on it.
func RelaunchReplacesStalePlugin(ctx context.Context, c Claim, floor, daemonContract int, pluginRelaunchable bool, noPluginInstall func(context.Context, Claim) (bool, error)) (bool, error) {
	if !pluginRelaunchable || ServesPlugin(c.PluginContract, floor, daemonContract) || c.UpdateRound != "" {
		return false, nil
	}
	return InstallsPlugin(ctx, c, noPluginInstall)
}

// InstallsPlugin says whether c's launch installs a plugin, the last term of each stale-plugin
// rule (RelaunchReplacesStalePlugin, internal/daemon's staleForTheLane), asked of noPluginInstall
// with ctx only once the cheap terms found c stale: nil is every launch installing one, and a
// read that fails is the error, with false beside it.
func InstallsPlugin(ctx context.Context, c Claim, noPluginInstall func(context.Context, Claim) (bool, error)) (bool, error) {
	if noPluginInstall == nil {
		return true, nil
	}
	none, err := noPluginInstall(ctx, c)
	return err == nil && !none, err
}

// relaunchReplacesStalePlugin is the shared rule over the Deps this machine already holds
// (RelaunchReplacesStalePlugin), rather than a question put to internal/api, which imports this
// package and not the other way round: whether a task waiting for this ready or idle claim raises
// its relaunch onto the current plugin instead of being sent (sendPending, StaleTask).
//
// A failed read cannot establish that a relaunch moves the claim's plugin, so its task is left to
// the existing process, whose calls the API still serves until a relaunch is under way.
func (m *Machine) relaunchReplacesStalePlugin(ctx context.Context) bool {
	reading, cancel := m.bounded(ctx)
	replaces, err := RelaunchReplacesStalePlugin(reading, m.claim, m.deps.PluginFloor, m.deps.PluginContract, m.deps.PluginRelaunchable, m.deps.NoPluginInstall)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.log.Warn("supervise: the read of whether this claim's launch installs a plugin failed, so its task raises no stale-plugin relaunch",
				"pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract, "error", err)
		}
		return false
	}
	return replaces
}

// NoPluginSourceMessage is logged whenever a daemon that can relaunch nothing onto a plugin
// (supervise.Deps.PluginRelaunchable false, LEGION-164's degraded Kubernetes mode) finds a stale
// process instead of relaunching it: staleRegistration here, refreshStalePlugins
// (internal/daemon/daemon.go) at boot.
const NoPluginSourceMessage = "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto; set runtime.kubernetes.plugins"
