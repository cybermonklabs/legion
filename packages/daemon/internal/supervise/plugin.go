package supervise

import (
	"context"
	"fmt"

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

// refreshPlugin is the claim's process found to speak a plugin contract this daemon does not: at
// boot, re-adopting a claim whose recorded contract is an earlier daemon's, or none at all (the
// first boot on this release); or, uncharged, a registration that still differs from the daemon's
// but was not itself the registration a relaunch was already made for (staleRegistration, which
// charges that case instead). It is never reached for a claim whose plugin is current — a claim
// still launching is left to its own registration to decide — but it re-checks the comparison
// before doing anything, because the boot's own decision runs later than the post that queued it:
// a registration may have landed, recording the daemon's contract, in between, and such a claim is
// left alone rather than relaunched for a fact already fixed.
//
// The lane has one act, and it asks the claim's worker nothing: the process is replaced onto this
// daemon's plugin (relaunchStale). The lane asked first until this change — a claim whose plugin
// had the ready_for_update op was given an update round of its own and kept running until it
// answered — and that ask cost a second paced wake and a model turn for every live session,
// which is what took INFRA's wake queue 6 h 23 min to drain at the boot of 2026-11-10
// (dispatch://INFRA-2712). What the ask bought is the turn in flight alone: the relaunch keeps
// the pod and the disk under every runtime, so a worker loses what that turn has not pushed and
// no workspace with it.
//
// That turn is not spent either: a claim in one is left running and the relaunch waits for it
// (holdStaleRelaunch, which turnEnded runs back through here), because a worker the lane asks
// nothing is exactly the worker whose unpushed turn this relaunch would throw
// away — the harm the wait exists to end, measured live on 2026-10-30, when an issue's claims
// came up on the previous image. Nor is the work the turn left running in the background: a
// worker's process reports what it runs (Deps.ClaimActivity), and the relaunch waits for that
// report to say nothing runs, at or after the claim's last turn began. A report of running work,
// no report since that turn began, and a read the store could not answer each hold the relaunch
// (ReplacementHold, holdsReplacement): the process, its child processes and its task stay, no
// wake is parked and no credit is taken, and the claim stays stale, which is the refresh still
// owed. The report that says the work has ended raises it again (internal/api's activity route,
// through internal/daemon's raiseStaleRefresh, which posts it to a claim the lane's pass would
// post, in a turn or not), as do the turn-end retry, the next sweep and the next boot pass. The
// wait costs the lane nothing: such a claim holds no round open, nothing else of its pod waits on
// it, and the machine already waits a turn out this way for a held suspension. The wait for a turn
// is not unbounded either: the turn ends, or the process dies or is suspended, and letGo drops the
// mark with it. The wait for reported work has no bound of its own while that work runs, and the
// claim's next task waits with it (staleRefusesClaim, sendPending): an operator's suspension of the
// claim ends it, and the work with it. A suspension already held for that same
// turn (holdSuspension) changes none of this: the relaunch waits as it does for any other turn,
// and the turn's end runs the suspension rather than the relaunch (turnEnded), which stops the
// process this lane would have replaced and launches nothing in its place. Nothing is lost by
// waiting — the claim's next resume comes up on this daemon's plugin by itself — and what the
// wait keeps is the turn the relaunch would otherwise have cut, which is the whole point of the
// lane. A held suspension outside a turn, one a launch retained, is relaunched where it stands:
// replaceProcess ends that hold in a suspension rather than a launch (endHeld), and the
// suspension, not this lane, decides what follows. The other caller of relaunchStale is the
// stale registration (staleRegistration), whose claim is registering rather than in a turn.
//
// A claim whose process holds no capability is decided nothing (HoldsCapability): a suspended, a
// failed, a launching or a queued claim has no process to replace, and the one its next launch
// starts speaks this daemon's contract by itself, so a relaunch raised here would start a
// process nobody asked for — an operator's suspension ended by a lane that only meant to change
// a plugin. The controller's claim is no exception: what it is spared is the wait for its turn,
// not the need for a process to replace. This is the one state guard this function has, and it
// is new with the deletion of the round: the branch that opened one tested HoldsCapability
// itself, so until now every claim with no running process took that branch and never the
// relaunch. The daemon's own pass reads the same rule before it posts (refreshStalePlugins in
// internal/daemon), but that pass is not the only way in — turnEnded runs a held relaunch back
// through here (afterTurn), with the claim in whatever state the turn's end left it — so the
// guard belongs here rather than in the pass alone.
//
// The project controller's own claim keeps the immediate relaunch, whatever contract it records,
// and it keeps it mid-turn and whatever it reported: its pod holds no issue workspace, so it has
// nothing to push, which is the whole reason a worker's turn is waited out and the controller's
// is not, and its plugin reports no activity at all. Its wake is exempt from the pacing too
// (reserveWake), so the one session an operator reads a running wave through comes back ahead of
// the wave it is reading.
//
// What it does once it decides the claim is still stale is exactly repoint: the turn in flight is
// interrupted and its task kept waiting for the relaunch to send again, a held suspension ends in a
// suspension rather than a relaunch (endHeld), and otherwise the recorded session is resumed on a
// new process (launch). Nothing here is charged — the process did nothing wrong; it simply
// predates this daemon's plugin — and the loop this could otherwise become is closed by the budget
// ready alone resets: a claim whose new process never reaches ready at the generation this starts
// keeps whatever LaunchFailures a true launch failure already charged it, and a registration that
// arrives at that generation still speaking the old contract is not this path's to decide again —
// it is staleRegistration's, which charges it.
//
// relaunchStale can refuse the relaunch it starts — a tree lifecycle cleanup already reserved, a
// moved epoch, a transient store error — so when no suspension is already held (m.held nil, the
// case replaceProcess would launch rather than end in a suspension) that same check runs there
// first, before the Warn or interrupted's turn recovery: a refused attempt returns having
// changed nothing, exactly as stale as it found it, and the orphan sweep's re-post of
// StalePlugin for it (refreshStalePlugins in internal/daemon) is a true no-op until the
// refusal clears. A held suspension is checked nothing there, since replaceProcess ends it in a
// suspension (endHeld) rather than a launch, and endHeld makes no launch-path call to refuse.
// launch rechecks the same thing inside replaceProcess's own call — that second check is the price
// of keeping launch whole, the same price relaunchAfterFailure already pays (budgets.go).
// Interrupting an already-interrupted turn (interrupted) is itself a no-op, the pending delivery
// already marked, so a retried attempt never re-delivers or charges a task twice.
//
// A claim that already holds a wake of any kind is decided nothing at all, whichever branch it
// would reach: it returns here having taken no token and changed nothing. That is what makes the
// sweep's re-posts free — the sweep posts StalePlugin to every stale live claim at every tick and
// skips a claim that already holds a round, one whose process is gone and one no install can
// move (refreshStalePlugins in internal/daemon), so a claim whose relaunch is merely queued is
// posted again every minute of a wave, and a second reserve would charge it the rate again each
// time. The wake that waits is a launch of this same claim, which brings its process up on this
// daemon's plugin by itself, so a relaunch raised over it would replace that wake, take a second
// token, and do what the wake was already going to do. Nothing is lost by returning: the sweep's
// next post decides the claim again as it stands then, once its wake has run.
//
// Every relaunch this lane raises waits under a wake kind of its own (WakePluginRefresh), the
// controller's immediate one included: it is the lane's wake wherever it runs, and a reader of
// the daemon's state tells the refresh of a fleet from the launches that start a tree's work by
// that kind alone (dispatch://INFRA-2712 R4). The other caller of relaunchStale passes the
// launch kind instead, because it is one claim's own launch (staleRegistration).
//
// credit is the credit of the refresh gate taken for this claim, or nil, before this decision
// was asked for (RefreshGate, dispatch://INFRA-2712 R1): the daemon's pass takes one for each
// claim it posts and hands it over on the event (StalePlugin.Credit). The machine holds it from
// here while the launch of the relaunch this raises is owed on the claim — its wake in the
// pacing, held by the pause's gate or parked at its issue pod's start gate, or its retry on
// TimerRelaunch — and the end of the first decision that leaves none owed gives it back, which
// is where every credit of this lane goes back (refreshCredit, laneLaunchOwed, endRefreshLane).
// Every return below that raises no relaunch is such an end, because the lane gave up nothing by
// it and the next sweep will decide this claim again: the contract already current, a wake
// already held, no process to replace, and the turn this relaunch waits out, whose own end runs
// the relaunch back through here.
//
// A post that arrives carrying a credit over a machine that already holds one gives the new
// credit straight back to the gate, keeping the one held for the launch it was taken for. The pass
// reads the views the machines last published, so a wake parked a moment before it counted is
// one its reading misses (internal/daemon's parkedWakes), and the post that reading raises
// reaches a machine whose refresh is already waiting. A machine holds one credit, so taking the
// second in place of the first would leave the first held by nothing: the decision would return
// at the guard below over the wake already waiting, that wake's turn would give back one credit
// for two admissions, and the other would wait for a sweep's correction to take it back
// (reclaimCredit).
//
// A decision reached with no credit asks the gate itself, at the guard below, which is the
// machine's one ask of it (admitRefresh). Five roads reach that guard holding none, and the last
// of them is no post at all. The controller's claim is posted uncredited because its wake is
// outside the pacing (reserveWake), and the guard spares it rather than asking for it. A claim the
// pass read in a turn is posted uncredited because its relaunch takes no wake now
// (holdStaleRelaunch, R2); the credit such a post does carry is the window where the claim the
// pass read (Machine.Published) and this machine disagree — a claim read idle that has started a
// turn since — and the end of this decision gives it back (endRefreshLane). A claim the pass read
// held for its process's report is posted uncredited for the same reason (ReplacementHold,
// internal/daemon's refreshStalePlugins): this machine reads that report again here, and finds it
// settled only where a report landed between the pass's read and this decision. The settled
// report of a stale claim raises its refresh uncredited too (internal/daemon's
// raiseStaleRefresh, which internal/api's activity route calls): it is one claim's report, outside
// the pass whose pacing the credits are. And the relaunch a turn's hold left waiting comes back
// through here at the turn's end, with no credit of its own and the claim in whatever state that
// end left it (afterTurn).
func (m *Machine) refreshPlugin(ctx context.Context, trigger string, credit *RefreshCredit) error {
	if credit != nil {
		if m.refreshCredit != nil {
			// This machine already holds a credit: the post's own goes back.
			credit.Release()
		} else {
			m.holdCredit(credit)
		}
	}
	if m.claim.PluginContract == m.deps.PluginContract {
		return nil
	}
	if m.wake != nil {
		return nil
	}
	if !HoldsCapability(m.claim.State) {
		return nil
	}
	if m.holdsReplacement(ctx, trigger) {
		return nil
	}
	controller := claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)
	if !controller && m.refreshCredit == nil {
		c := m.admitRefresh()
		if c == nil {
			m.log.Info("supervise: this claim's stale-plugin relaunch reached the refresh gate with no credit of its own and the gate is full; its relaunch waits for the next sweep",
				"state", m.claim.State, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
			return nil
		}
		m.holdCredit(c)
	}
	return m.relaunchStale(ctx, WakePluginRefresh, trigger)
}

// holdStaleRelaunch leaves the relaunch waiting for the agent's turn to end (turnEnded), which
// re-decides it through refreshPlugin as it stands then: by that point the claim is idle, so the
// relaunch runs where the process's report says nothing of its own runs, and waits again for
// that report where it does not (holdsReplacement); a registration that recorded this daemon's
// contract meanwhile leaves it alone — as does a suspension held for that same turn, which the
// turn's end runs first and which ends the process this relaunch was for. It is the hold of a turn
// (HoldTurn), and its one caller is the replacement hold's act (holdsReplacement), which reaches it
// only for a claim in a turn that records a process and is not the project controller's
// (claimHold): from the lane's own decision (refreshPlugin), for a pass, for the raise of a
// settled report the process sent inside its turn, whose turn's end then re-decides the relaunch
// at once, and for the turn-end retry of a claim still working, and from a stale re-registration
// in a turn (staleRegistration). trigger is the pass or the request that found the claim, carried
// so the line the relaunch logs names it. A sweep finds the same claim every tick while its turn
// runs, so only the first of them logs; the rest replace the trigger and say nothing.
//
// A claim in a turn takes no admission of the refresh gate, and the relaunch its turn's end
// runs asks for one where every uncredited relaunch of this lane asks, at refreshPlugin's own
// guard (afterTurn, dispatch://INFRA-2712 R2). A wait of a turn is minutes, and a credit held
// through it is one of the K the lane has spent on a claim that raises nothing with it: at a
// fleet whose stale claims are mostly working, the lane would admit its whole minute of the
// pacing and relaunch nobody.
//
// The daemon's own pass posts such a claim with no credit at all, reading the state the claim's
// machine last published (Machine.Published, refreshStalePlugins in internal/daemon). That read and
// this decision can disagree — a decision that lands between them can start the turn of a claim
// read idle, or end the turn of one read working — so a post that reaches this call carrying a
// credit is exactly that window, and the end of this decision gives the credit straight back,
// since it leaves no launch of the lane owed (endRefreshLane). The window costs the claim one
// sweep, which is what an imperfect skip costs the pass everywhere else it makes one.
func (m *Machine) holdStaleRelaunch(trigger string) {
	if m.staleRelaunch == nil {
		m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end",
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
			"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	}
	m.staleRelaunch = &trigger
}

// relaunchStale replaces the claim's process now, onto this daemon's plugin: the one act of the
// stale-plugin lane, for a claim no turn is running on. Its two callers are refreshPlugin — for a
// stale claim that is idle, for one whose turn has just ended, and for the controller's, whose
// turn is never waited out — and staleRegistration, whose own registration is refused in the same
// decision. trigger names what found the claim ("boot", "sweep", "activity", "registration"), for
// the line it logs. refreshPlugin states what the relaunch does and what refuses it.
//
// kind is which of those two callers raised this relaunch, and it is the wake kind the launch
// waits under: WakePluginRefresh for the lane's own pass over a fleet, WakeLaunch for the
// registration, which is one claim's own launch and outside the lane the gate bounds
// (dispatch://INFRA-2712 R4, RefreshGate). It is carried on the relaunch's intent rather than
// passed down the launch path, because the launch path is every launch's and knows nothing of
// the lane that raised this one (relaunchMarked, markPluginRelaunch, reserveWake).
//
// The relaunch marks the claim where its launch starts the process that replaces the stale one
// (relaunchMarked, launchNow), which is what keeps the registration that follows a relaunch that
// ran from being relaunched again for free (staleRegistration). A registration of the old
// process that arrives while that launch still waits its turn meets no mark of this relaunch,
// because none is written until the launch starts; staleRegistration's own guard is what answers
// it, and stops a second relaunch being raised over the wake the first one parked.
func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	if m.held == nil {
		if err := m.checkLaunch(ctx); err != nil {
			// The relaunch reserves nothing, so the credit it was admitted on goes back at the
			// end of this decision, which raised no wake (endRefreshLane): this return is as far
			// as it gets, and the next sweep raises it again once the refusal clears
			// (refreshStalePlugins in internal/daemon).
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
// suspended, with nothing relaunched and the mark exactly as it found it, and the next
// stale-plugin pass raises the relaunch again (refreshPlugin, the daemon's refreshStalePlugins).
// The mark costs no write of its own either: the launch that commits it writes the claim as it
// starts (commitPluginRelaunch, launchTries).
//
// The intent names one launch and no other: a later launch of this machine, raised by something
// else, marks nothing for this relaunch. The launch that took it holds it by then — the gate
// takes it onto the wake it parks, and launchNow consumes it where no gate held it
// (takePluginRelaunch) — and an intent no launch took is dropped where every decision ends, so
// this function drops none of its own (endRefreshLane).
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
// waits under, and the one the retries relaunchAtProbe and relaunchRefused arm are recorded under —
// relaunchRefused's for a lifecycle check the store did not answer and for the launch check's
// refusal while a project release holds every start alike — so it is what keeps the refresh credit
// the launch was admitted on while the launch is owed (waitsUnder, laneLaunchOwed). The retries of
// a start that waits for the session store, for its pod's update round or for a project release
// the runtime met are the exception (startWaitsForStore, startWaitsForPodRound,
// startWaitsForRelease): they wait under the launch kind and keep no credit (relaunchLater lists
// each caller and what it records, and why the release's refusal at the launch check costs the
// lane nothing).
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
// stale-plugin relaunch raised. It is the one read of that kind: by the wake gate (reserveWake),
// by a try a gate holds (heldTryWake), and where a retry is armed to be recorded under it
// (launchAfter, relaunchAfterFailure, relaunchAtProbe). A wake's kind is read here off the intent
// of the launch it holds as the wake is made, but nothing ties the kind a retry is recorded under
// to the intent its closure restores (retryHolding): the two agree, and with them the kind a
// launch waits under and the kind its refresh credit is held for (laneLaunchOwed), only because
// each caller of relaunchLater passes the kind of the intent its retry restores, which
// relaunchLater states with the list of those callers.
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
// process can run in: the event's own Trigger names what posted it (boot or sweep for the pass,
// activity for the raise of a settled report), and its Credit is the credit of the refresh gate
// the pass took for this claim, or nil, which the machine then holds for the relaunch it is about
// to raise (refreshPlugin, refreshCredit).
func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	stale := ev.(StalePlugin)
	return m.refreshPlugin(ctx, stale.Trigger, stale.Credit)
}

// staleReplacementOverturned is the fact an automatic stale-plugin replacement was raised for,
// read again at the turn of the wake that would let the process go: a wake can wait tens of
// minutes in a wave, and what made the replacement right can be gone by then. Three things end
// it, and each leaves the claim better off than the replacement would. Its recorded plugin
// contract is this daemon's: a registration landed inside the wait — the process reconnected and
// registered current, or a relaunch of another path got there first — so there is nothing left
// to replace. The claim has started a turn: the worker is working, and a relaunch now is exactly
// the cut turn the whole lane is built to avoid (holdStaleRelaunch).
// Or the process has reported work of its own running since the wake parked, or the store cannot
// read its report (holdsReplacement): the replacement would end that work. Each writes a line, and
// the next stale-plugin pass, the turn-end retry or the report that the work has ended raises the
// replacement again. A claim that records no process is overturned by its contract alone: the
// launch its wake holds lets no process go (the hold's first step, claimHold), as the retry of a
// launch whose write failed after its let-go does.
//
// Its one caller is runWake, ahead of the launch's own lifecycle recheck and the turn take-back
// (StartsProcess), which is the only order in which the claim still holds what those two would
// spend, for the wakes that replace a process that can hold reported work: the lane's own
// (WakePluginRefresh) and the two a stale re-registration parks (wake.readsHold). The wake an
// initial registration parks reads none of it, since no report can exist at that process's
// launch (staleRegistration).
func (m *Machine) staleReplacementOverturned(ctx context.Context) bool {
	if m.claim.PluginContract == m.deps.PluginContract || m.claim.State == StateWorking {
		m.log.Info("supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass",
			"state", m.claim.State, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract)
		return true
	}
	return m.holdsReplacement(ctx, "wake")
}

// staleRegistration is what register and reregister run once they have recorded the plugin
// contract the request declared, whatever it is: a registration whose contract still differs from
// the daemon's is relaunched onto the current one, and the registration itself is refused with the
// sentence that tells the plugin why (claim.StalePluginContract) — the agent that just registered
// is not the one the relaunch starts, and pi-legion exits on the 4xx, so its own log then says why.
// The refusal is settled before the relaunch runs, and goes out then to a caller that waits for an
// answer settled early, and the relaunch waits, bounded, for that caller to have written it out
// (answerEarly, Machine.HandleAnswering): the relaunch stops the process the agent runs in before
// it starts the replacement (stopsFirst), so an agent refused only once the decision ended would be
// stopped mid-request and never read why. An error the relaunch meets after that is still the
// decision's answer, which such a caller logs as the decision's end (internal/api's registration).
// The relaunch is charged only when it is the second relaunch in a row still to find the daemon's
// contract: the claim remembers, in PluginRelaunchFor, the contract its last relaunch was made
// for, so a registration that still differs while PluginRelaunchFor already names this daemon's
// contract means the plugin or the image the relaunch put the process on is itself behind this
// daemon, and relaunching it again for free would loop;
// relaunchAfterFailure charges it instead and ends it in a worker-died once the launch budget runs
// out. Every other stale registration — PluginRelaunchFor unset, or made for a contract this daemon
// has since moved past — is relaunchStale's uncharged relaunch. This path asks the worker nothing,
// as the lane's own pass asks nothing (refreshPlugin): the agent that just registered is refused
// and its process exits on that refusal, so a question put to it here would wait for an answer no
// running turn could give.
//
// A registration that already speaks this daemon's contract ends a plugin round left over the
// claim (endCurrentPluginRound): no daemon on this release opens one, and the claim of a round an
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
// no relaunch for it either, and api's staleClaim).
//
// A read of whether the claim's launch installs a plugin that fails decides nothing here: the
// registration stands, accepted and charged nothing, and one Warn line names the read's error,
// never a cause it did not establish. A read that fails because ctx ended, the daemon stopping,
// says nothing of the store, and no line is written for it. The stale-plugin lane reads the claim
// again at its next sweep, and relaunches it then where an install moves it and this daemon can
// relaunch at all (internal/daemon's refreshStalePlugins).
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
// A registration whose uncharged relaunch the launch check refuses with nothing but routine waits
// (wait.OnlyRoutine), the project release's hold of every start (internal/daemon's
// errProjectReleased), is refused as every stale one is and charged nothing, with one line at
// Info saying the release holds the relaunch (staleRelaunchHeldLine), since relaunchStale
// returned having changed nothing; every other error of either relaunch is answered as it was.
//
// The relaunch this path raises keeps the launch kind, where the refresh lane's carries one of
// its own (WakePluginRefresh, refreshPlugin). It is this claim's own launch, answering the
// registration in front of it rather than working through a fleet, and a reader of the daemon's
// state counting what the refresh has left to do must not count it (dispatch://INFRA-2712 R4).
// The charged path beside it raises no stale-plugin intent at all, so its launch takes the kind
// every launch takes (relaunchAfterFailure, launchAfter). Both let the stale process go as one
// that ran an older plugin (endStalePlugin), which is what their launch records of what it ended.
//
// reregistration says which caller this is. A re-registration of the recorded session (reregister)
// comes from a process that can hold acknowledged work: it reads the replacement hold before
// anything is relaunched or charged (holdsReplacement). A hold accepts the registration — no
// refusal, which the plugin would exit on, no relaunch and no charge — and writes its line once; a
// hold for a turn waits for that turn's end (holdStaleRelaunch). Where the
// hold lets the replacement through, the wake its relaunch parks, uncharged or charged, reads the
// hold again at its turn (wake.readsHold, staleReplacementOverturned). An initial registration
// (register) keeps its decision as it was, wakes included: its launch wrote a new generation,
// which cleared the activity report, and no secret existed before the registration answered one,
// so no report can exist to hold it.
func (m *Machine) staleRegistration(ctx context.Context, got int, reregistration bool) error {
	if got == m.deps.PluginContract {
		return m.endCurrentPluginRound(ctx)
	}
	reading, cancel := m.bounded(ctx)
	installs, err := InstallsPlugin(reading, m.claim, m.deps.NoPluginInstall)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.log.Warn("supervise: a registration on another plugin contract stands unjudged: the read of whether this claim's launch installs a plugin failed; the stale-plugin lane reads it again at its next sweep",
				"pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "error", err)
		}
		return nil
	}
	if !installs {
		m.log.Warn("supervise: this claim's launch installs no plugin, so no relaunch can move its contract; the registration stands, and the pod its issue gets after its idle release brings the new image",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	if !m.deps.PluginRelaunchable {
		m.log.Error(NoPluginSourceMessage,
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	if reregistration {
		if m.holdsReplacement(ctx, "registration") {
			return nil
		}
		m.reregistering = true
		defer func() { m.reregistering = false }()
	}
	refusal := claim.StalePluginContract(got, m.deps.PluginContract)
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
		if wait.OnlyRoutine(err) {
			m.log.Info(staleRelaunchHeldLine, "pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "error", err)
			err = nil
		}
	}
	if err != nil {
		return err
	}
	return refusal
}

// staleRelaunchHeldLine is the line of a stale registration whose uncharged relaunch the launch
// check held with a routine wait (staleRegistration), at Info, the registration refused as every
// other stale one is.
const staleRelaunchHeldLine = "supervise: a registration on another plugin contract reached a claim whose relaunch the project release holds; nothing is relaunched or charged here"

// StaleRefusesCalls is the stale-plugin refusal's own rule, held in one place because two
// packages decide by it: whether a daemon speaking daemonContract would refuse this claim's own
// `legion` calls for the contract its process speaks. pluginRelaunchable is whether that daemon
// can relaunch onto a plugin at all (Deps.PluginRelaunchable, api.Options.PluginRelaunchable)
// and noPluginInstall whether this claim's own launch installs one (Deps.NoPluginInstall,
// api.Options.NoPluginInstall); nil is every launch installing a plugin, which is what a tmux
// daemon and a harness that builds neither hold.
//
// The terms are the three a stale claim is refused by: the recorded contract is not this
// daemon's, the claim is in no update round — a round's whole point is that the daemon serves
// the claim on its contract of before the round until the round ends — and a relaunch onto this
// daemon's plugin can reach it at all. Two claims no relaunch can ever bring forward are
// therefore served rather than refused. A claim whose launch installs no plugin — a Claude Code
// role's in a pod, whose plugin is the image's own claude-envoy — is served on whatever
// contract it records, at this release's own or below it, because nothing but a new image moves
// that plugin; and on a daemon that can relaunch onto no plugin (LEGION-164's degraded
// Kubernetes mode) every stale claim is served, since no relaunch is coming for any of them.
// Refused there, such a worker would wait on a replacement process that is never started.
//
// The cheap terms are asked first, and noPluginInstall only of a claim they find stale, with ctx,
// the context of the call that asks: under Kubernetes the daemon's answer reads the plan of the
// claim's issue from its store for a role that is none of Legion's (internal/daemon's
// noPluginInstall), and every `legion` call of a claim, every send of its task and every count of
// the state asks this rule. A read of it that fails is the error, and the answer beside it is
// false, which no caller may take for a fact: each logs the error once and refuses nothing on it.
//
// Each caller adds the term that is its own, and none may copy another's. internal/api's
// staleClaim adds that the claim is in no turn, because a worker in a turn is served so that it
// can push what that turn holds before the relaunch its end releases (holdStaleRelaunch);
// internal/api's activity route adds no term: it hands a stale claim's report to the machine in a
// turn or not, and raises the claim's refresh after a settled one in a turn or not, since the
// machine holds a refresh raised in a turn for that turn's end; staleRefusesClaim below adds
// nothing, because the one place it is asked has answered the turn term already (sendPending).
// Holding the three shared terms here is what keeps the readers from drifting apart: drift one way
// and a task is held back for a claim the API serves, which waits for a relaunch nothing is
// making; drift the other and a task reaches a claim whose every `legion` call is refused, which
// buys a model turn the worker can do nothing in and puts the claim in a turn, postponing the very
// relaunch it is waiting for.
func StaleRefusesCalls(ctx context.Context, c Claim, daemonContract int, pluginRelaunchable bool, noPluginInstall func(context.Context, Claim) (bool, error)) (bool, error) {
	if !pluginRelaunchable || c.PluginContract == daemonContract || c.UpdateRound != "" {
		return false, nil
	}
	return InstallsPlugin(ctx, c, noPluginInstall)
}

// InstallsPlugin says whether c's launch installs a plugin, the last term of each stale-plugin
// rule (StaleRefusesCalls, internal/daemon's staleForTheLane), asked of noPluginInstall with ctx
// only once the cheap terms found c stale: nil is every launch installing one, and a read that
// fails is the error, with false beside it.
func InstallsPlugin(ctx context.Context, c Claim, noPluginInstall func(context.Context, Claim) (bool, error)) (bool, error) {
	if noPluginInstall == nil {
		return true, nil
	}
	none, err := noPluginInstall(ctx, c)
	return err == nil && !none, err
}

// staleRefusesClaim is whether this daemon would refuse the claim's own `legion` calls because
// its plugin is stale, and it is what holds a pending delivery back (sendPending): a task handed
// to a claim whose every `legion` call is refused buys a model turn in which the worker can read
// the task and do nothing with it — no grant, no handoff, no phase op — and the turn puts the
// claim in a turn, which postpones the one thing the claim is waiting for, the relaunch this
// lane holds until that turn ends (refreshPlugin, holdStaleRelaunch).
//
// It is the shared rule over the Deps this machine already holds (StaleRefusesCalls, which
// states the rule and what each caller adds to it), rather than a second copy of it or a
// question put to internal/api, which imports this package and not the other way round.
// staleClaim's fourth term, that the claim is in no turn, is answered before this is asked:
// sendPending hands nothing to a claim that is not ready or idle, so every claim that reaches
// this is out of a turn, which is the claim staleClaim refuses.
//
// A read the rule makes that fails holds nothing back: one Warn line names its error, and the
// task goes on to the rest of sendPending's terms, as it does for a claim the API serves. Each
// `legion` call of the claim is judged again when it comes (internal/api's staleClaim). A read
// that fails because ctx ended, the daemon stopping, writes no line.
func (m *Machine) staleRefusesClaim(ctx context.Context) bool {
	reading, cancel := m.bounded(ctx)
	refused, err := StaleRefusesCalls(reading, m.claim, m.deps.PluginContract, m.deps.PluginRelaunchable, m.deps.NoPluginInstall)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			m.log.Warn("supervise: the read of whether this claim's launch installs a plugin failed, so its task is not held back for a stale plugin",
				"pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract, "error", err)
		}
		return false
	}
	return refused
}

// NoPluginSourceMessage is logged whenever a daemon that can relaunch nothing onto a plugin
// (supervise.Deps.PluginRelaunchable false, LEGION-164's degraded Kubernetes mode) finds a stale
// process instead of relaunching it: staleRegistration here, refreshStalePlugins
// (internal/daemon/daemon_reconciliation.go) at boot.
const NoPluginSourceMessage = "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto; set runtime.kubernetes.plugins"

// RefreshHold is why an automatic stale-plugin replacement may not replace the claim's process
// now (ReplacementHold), or HoldNone where it may. It is the replacement hold's own word, apart
// from the session-name hold (Hold), and it is what the hold's line names (holdsReplacement).
type RefreshHold string

const (
	// HoldNone lets the replacement through.
	HoldNone RefreshHold = ""
	// HoldTurn is a claim in a turn: the replacement waits for that turn's end
	// (holdStaleRelaunch).
	HoldTurn RefreshHold = "turn"
	// HoldBackground is a report, read at or after the claim's last turn began, that names
	// background work of the process's own still running.
	HoldBackground RefreshHold = "background"
	// HoldUnreported is a process with no report of this launch, or none read since the claim's
	// last turn began: no report is no proof that nothing runs.
	HoldUnreported RefreshHold = "unreported"
	// HoldReadFailed is a report the store could not read.
	HoldReadFailed RefreshHold = "read-failed"
)

// ReplacementHold is the one rule that decides whether an automatic stale-plugin replacement may
// replace the claim's process now, read over the claim c and the activity report of its launch as
// the store answers it (report) or the store's failure to read it (readErr). A report with no time
// is no report: the store answers zero for a launch that has reported nothing, for a report of
// another launch and for a row whose report has no time, and claim.ReadSessionWork reads a zero
// time as unreported. It reads, in this order, and the first that matches decides: the steps that
// read the claim alone (claimHold), where a claim that records no process and the project
// controller are never held and a claim in a turn is held for that turn; a read that failed holds;
// and the report is read against the claim's last turn's start (claim.ReadSessionWork): no report,
// or one read before that start, holds as unreported, one that names running work holds as
// background, and one that names none lets the replacement through.
//
// Its readers are the machine's decisions (holdsReplacement) and the daemon's stale-plugin pass,
// which posts a claim this rule holds with no credit of the refresh gate (internal/daemon's
// refreshStalePlugins).
func ReplacementHold(c Claim, report ActivityReport, readErr error) RefreshHold {
	if hold, decided := claimHold(c); decided {
		return hold
	}
	return reportHold(c, report, readErr)
}

// claimHold is the steps of the replacement hold that read the claim alone, the first three of the
// rule (ReplacementHold), in its order: a claim that records no process is never held, since no
// launch over it lets a process go; the project controller is never held, since it keeps its
// immediate relaunch and its plugin reports no activity; and a claim in a turn is held for that
// turn. decided is whether one of them decided; where none did, the claim's report decides
// (reportHold), so a reader reaches the store only then (holdsReplacement).
func claimHold(c Claim) (hold RefreshHold, decided bool) {
	switch {
	case c.Locator == nil, claim.IsController(c.Role, c.Issue, c.Tree):
		return HoldNone, true
	case c.State == StateWorking:
		return HoldTurn, true
	}
	return HoldNone, false
}

func reportHold(c Claim, report ActivityReport, readErr error) RefreshHold {
	if readErr != nil {
		return HoldReadFailed
	}
	switch claim.ReadSessionWork(report.At, c.LastTurnStart, report.Background) {
	case claim.WorkRunning:
		return HoldBackground
	case claim.WorkSettled:
		return HoldNone
	default:
		return HoldUnreported
	}
}

// loggedHold is a replacement hold and the launch it was decided for: the one a machine last named
// in its line (Machine.loggedHold), or the one its last decision of the hold found
// (Machine.refreshHold).
type loggedHold struct {
	hold       RefreshHold
	generation uint64
}

// RefreshHeld is one decision of the replacement hold that held a claim's automatic stale-plugin
// replacement (holdsReplacement), as the machine tells it (Deps.RefreshHeld): the hold, the launch
// it holds (Generation), and the store's failure where the decision could not read that launch's
// activity report (ReadErr). A turn's hold is decided over the claim alone (claimHold) and reads
// no report, so ReadErr is nil for it.
type RefreshHeld struct {
	Hold       RefreshHold
	Generation uint64
	ReadErr    error
}

// holdsReplacement reads the replacement hold over the machine's claim and acts on it, for the pass
// or the request named by trigger, and answers whether the replacement is held. The steps that read
// the claim alone come first and read no store (claimHold); where they leave the hold to the
// report (reportHold), the report the store holds for the launch the claim records now is read as
// launchActivity reads it (readLaunchActivity), but keeping the error: a failed read holds. A
// machine that wires no reader reads no report, which holds as unreported: a missing reader is no
// proof that replacement is safe.
//
// A hold for a turn waits for that turn's end (holdStaleRelaunch). Every other hold writes one Info
// line naming the hold, the launch, the report read (its time and its kinds), the claim's last
// turn's start, the trigger and, for a read that failed, the error: once for each change of hold or
// launch, not once for each sweep, since the sweep finds the same held claim every minute
// (Machine.loggedHold). A replacement the rule lets through forgets the hold last named, and so
// does a hold for a turn, whose own line is the latest the claim has then: a hold that comes back
// after either — at the turn of the wake that replacement parked, at a later pass whose gate was
// full, or at the end of that turn — names itself again. A hold parks no wake and writes nothing of
// the claim: the claim stays stale, which is the refresh still owed.
//
// Every hold, a turn's included, is told at each decision, once it is decided and before it acts
// (Deps.RefreshHeld), and is the hold the machine publishes (Machine.refreshHold,
// ClaimView.RefreshHold); a replacement the rule lets through tells nothing and ends the hold
// published.
func (m *Machine) holdsReplacement(ctx context.Context, trigger string) bool {
	hold, decided := claimHold(m.claim)
	var report ActivityReport
	var readErr error
	if !decided {
		report, _, readErr = m.readLaunchActivity(ctx)
		hold = reportHold(m.claim, report, readErr)
	}
	if hold == HoldNone {
		m.loggedHold, m.refreshHold = loggedHold{}, loggedHold{}
		return false
	}
	m.refreshHold = loggedHold{hold: hold, generation: m.claim.Generation}
	if tell := m.deps.RefreshHeld; tell != nil {
		telling, cancel := m.bounded(ctx)
		tell(telling, m.current(), RefreshHeld{Hold: hold, Generation: m.claim.Generation, ReadErr: readErr})
		cancel()
	}
	if hold == HoldTurn {
		m.loggedHold = loggedHold{}
		m.holdStaleRelaunch(trigger)
		return true
	}
	if m.loggedHold == m.refreshHold {
		return true
	}
	m.loggedHold = m.refreshHold
	attrs := []any{"hold", string(hold), "generation", m.claim.Generation, "reportedAt", report.At,
		"lastTurnStart", m.claim.LastTurnStart, "kinds", report.Kinds, "trigger", trigger}
	if readErr != nil {
		attrs = append(attrs, "error", readErr)
	}
	m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported", attrs...)
	return true
}

// recordActivity is the RequestActivity row: the activity report of a process whose plugin this
// daemon does not speak, which internal/api hands the machine rather than the store, so that the
// report is written in the order of the machine's own decisions and fenced by its launch and its
// session (fence). It writes the five activity columns alone (Deps.PutClaimActivity, the store's
// PutClaimActivity), onto the launch the request's secret authenticated; a report older than the
// one held is dropped by the store and answered as recorded. It records the report and nothing
// else: internal/api raises the claim's refresh after a settled one answers (internal/daemon's
// raiseStaleRefresh), and the machine decides that post as it decides every other
// (refreshPlugin), holding it for the turn's end where the claim is in a turn.
func recordActivity(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestActivity)
	if m.deps.PutClaimActivity == nil {
		return fmt.Errorf("supervise: the activity report of %s reached a machine that wires no store write for it", m.claim.Token)
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	known, err := m.deps.PutClaimActivity(writing, m.claim.Token, r.Generation, r.Activity)
	if err != nil {
		return fmt.Errorf("supervise: write the activity report of %s at generation %d: %w", m.claim.Token, r.Generation, err)
	}
	if !known {
		return fmt.Errorf("activity for %s at generation %d, which the store no longer holds: %w", m.claim.Token, r.Generation, claim.InvalidSecret)
	}
	return nil
}
