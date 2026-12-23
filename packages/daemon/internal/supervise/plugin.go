package supervise

import (
	"context"
	"errors"
	"fmt"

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

func (m *Machine) refreshPlugin(ctx context.Context, trigger string) error {
	if m.wake != nil {
		return nil
	}
	if !m.claim.PluginRefreshWanted() {
		return nil
	}
	if m.claim.State == StateWorking {
		m.holdStaleRelaunch(trigger)
		return nil
	}
	holds, err := m.pendingWorkHolds(ctx)
	if err != nil || !holds {
		return err
	}
	if canRefresh, err := m.pluginRefreshAvailable(ctx, m.claim.Pending.MinPluginContract); err != nil || !canRefresh {
		return err
	}
	return m.relaunchStale(ctx, WakePluginRefresh, trigger)
}

// NeedsPluginContract reports whether this registration cannot take work with the given floor.
func (c Claim) NeedsPluginContract(floor int) bool {
	return floor > 0 && c.PluginContract < floor
}

// PluginContractFloor is the requirement of an active start or unconfirmed delivery.
func (c Claim) PluginContractFloor() int {
	floor := c.Start.MinPluginContract
	if c.Pending != nil && c.Pending.ConfirmedAt.IsZero() {
		floor = max(floor, c.Pending.MinPluginContract)
	}
	return floor
}

// PluginRefreshWanted is the cheap check for a sweep or an unsent task.
func (c Claim) PluginRefreshWanted() bool {
	p := c.Pending
	return SaidReady(c.State) && HoldsWork(p) && p.ConfirmedAt.IsZero() && c.NeedsPluginContract(p.MinPluginContract)
}

// PluginRelaunchSpent reports whether a stale-plugin relaunch onto the plugin of daemon contract
// daemonContract has already run for the work this claim holds and started a process that still
// registered below that work's floor: the mark stays past the ready only then (ready). Another
// relaunch onto the same plugin would start the same older plugin again, so none is raised (R43:
// one restart with the work, no repeated futile launch). A daemon of another contract installs
// another plugin, so the mark spends nothing of its relaunch.
func (c Claim) PluginRelaunchSpent(daemonContract int) bool {
	return c.PluginRelaunchFor == daemonContract && c.PluginContract < daemonContract
}

// PluginContractUnavailable refuses a send without taking its pending work away. Delivery is the
// id of the pending delivery the refusal keeps owed, set where the machine decides it under its
// lock (gatePluginTask), so a caller matches its own request against it rather than reading the
// claim again; it is empty for a refusal of no one delivery.
type PluginContractUnavailable struct {
	Registered, Required int
	Delivery             string
	Cause                error
}

func (e *PluginContractUnavailable) Error() string {
	return fmt.Sprintf("plugin registered contract %d; the pending work requires contract %d: %v", e.Registered, e.Required, e.Cause)
}

func (e *PluginContractUnavailable) Unwrap() error { return e.Cause }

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
// decision. trigger names the pass that found the claim ("boot", "sweep", "registration"), for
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
	if err := m.checkLaunch(ctx); err != nil {
		// The relaunch reserves nothing: this return is as far as it gets, and the claim's
		// next post, turn's end or task raises it again.
		return err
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
// (interrupted), and the lifecycle recheck every launch makes can refuse it (launchAfter's
// checkLaunch) — and the launch it does raise can wait tens of minutes for its turn in the wake
// pacing and be abandoned at that turn (reserveWake, runWake). Each of those leaves the claim's
// process where it was, with nothing relaunched and the mark exactly as it found it, and the
// claim's next post, turn's end or task raises the relaunch again (refreshPlugin, sendPending).
// The mark costs no write of its own either: the launch that commits it writes the claim as it
// starts (commitPluginRelaunch, launchTries).
//
// The intent names one launch and no other: a later launch of this machine, raised by something
// else, marks nothing for this relaunch. The launch that took it holds it by then — the gate
// takes it onto the wake it parks, and launchNow consumes it where no gate held it
// (takePluginRelaunch) — and an intent no launch took is dropped where every decision ends, so
// this function drops none of its own (endRefreshLane).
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
// by a refusal at its turn, by a take-back the store refused, by a session's end that ended it, or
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
// process can run in: the event's own Trigger (boot or sweep) names the pass that posted it, and
// its Credit is the credit of the refresh gate that pass took for this claim, or nil, which the
// machine then holds for the relaunch it is about to raise (refreshPlugin, refreshCredit).
func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	return m.refreshPlugin(ctx, ev.(StalePlugin).Trigger)
}

func (m *Machine) gatePluginTask(ctx context.Context, p Delivery) (bool, error) {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return false, nil
	}
	canRefresh, err := m.pluginRefreshAvailable(ctx, p.MinPluginContract)
	if canRefresh && err == nil {
		m.raiseStaleTaskRelaunch()
	}
	if unavailable := (*PluginContractUnavailable)(nil); errors.As(err, &unavailable) {
		unavailable.Delivery = p.ID
	}
	return true, err
}

func (m *Machine) raiseStaleTaskRelaunchUnheard(ctx context.Context, p Delivery) (bool, error) {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) || m.asksRoot(p) {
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
	return m.gatePluginTask(ctx, p)
}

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

func relaunchForStaleTask(m *Machine, ctx context.Context, ev Event) error {
	p := m.claim.Pending
	if ev.(StaleTask).Generation != m.claim.Generation || m.launchWaits() || m.processGone ||
		m.send != nil || p == nil || !p.ConfirmedAt.IsZero() || !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return nil
	}
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	holds, err := m.pendingWorkHolds(ctx)
	if err != nil || !holds {
		return err
	}
	if canRefresh, err := m.pluginRefreshAvailable(ctx, p.MinPluginContract); err != nil || !canRefresh {
		return err
	}
	return m.relaunchStale(ctx, WakeLaunch, "task")
}

func (m *Machine) refreshOverturned() bool {
	return !m.claim.PluginRefreshWanted() || m.claim.State == StateWorking
}

func (m *Machine) pluginRefreshAvailable(ctx context.Context, floor int) (bool, error) {
	if m.claim.UpdateRound != "" {
		return false, nil
	}
	unavailable := func(why error) (bool, error) {
		return false, &PluginContractUnavailable{Registered: m.claim.PluginContract, Required: floor, Cause: why}
	}
	if m.claim.PluginRelaunchSpent(m.deps.PluginContract) {
		return unavailable(fmt.Errorf("a relaunch onto this daemon's plugin, contract %d, already ran for this work and its process registered below it",
			m.claim.PluginRelaunchFor))
	}
	if !m.deps.PluginRelaunchable || m.deps.PluginContract < floor {
		return unavailable(errors.New("the daemon cannot install a qualifying plugin"))
	}
	reading, cancel := m.bounded(ctx)
	defer cancel()
	installs, err := InstallsPlugin(reading, m.claim, m.deps.NoPluginInstall)
	if err != nil {
		return unavailable(err)
	}
	if !installs {
		return unavailable(errors.New("the claim's launch installs no plugin"))
	}
	return true, nil
}

// InstallsPlugin reports whether this claim's launch installs the daemon's plugin.
func InstallsPlugin(ctx context.Context, c Claim, noPluginInstall func(context.Context, Claim) (bool, error)) (bool, error) {
	if noPluginInstall == nil {
		return true, nil
	}
	none, err := noPluginInstall(ctx, c)
	return err == nil && !none, err
}
