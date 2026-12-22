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

// refreshPlugin rechecks whether the claim still needs a process on the
// current plugin. If a turn is running, that turn must end before the machine
// can decide the remaining work. A wake already waiting owns the next launch.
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

// NoticeRegistration is the process that declared the contract AdmitNotice checked.
type NoticeRegistration struct {
	Session    string
	Generation uint64
}

// AdmitNotice leaves publication and receipts to the caller. A parked replacement still
// checks stands before it starts, since the notice's run can end during the wait.
func (m *Machine) AdmitNotice(ctx context.Context, floor int, stands func(context.Context) (bool, error)) (NoticeRegistration, bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "AdmitNotice"
	if floor > 0 && (!SaidReady(m.claim.State) || m.claim.Session == "") {
		return NoticeRegistration{}, false, nil
	}
	if !m.claim.NeedsPluginContract(floor) {
		return m.noticeRegistration(), true, nil
	}
	return NoticeRegistration{}, false, m.refreshForNotice(ctx, &noticePluginRefresh{floor: floor, stands: stands})
}

func (m *Machine) noticeRegistration() NoticeRegistration {
	return NoticeRegistration{Session: m.claim.Session, Generation: m.claim.Generation}
}

// RefreshNoticeEnvoy repairs the admitted process only when the listener refused its missing
// Envoy launch capability. A replacement that still lacks it will not be restarted again.
func (m *Machine) RefreshNoticeEnvoy(ctx context.Context, checked NoticeRegistration, floor int, stands func(context.Context) (bool, error)) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "RefreshNoticeEnvoy"
	if m.noticeRegistration() != checked || m.claim.EnvoyNoticeRelaunched {
		return nil
	}
	return m.refreshForNotice(ctx, &noticePluginRefresh{floor: floor, stands: stands, envoy: checked})
}

func (m *Machine) refreshForNotice(ctx context.Context, notice *noticePluginRefresh) error {
	if err := m.rereadWait(); err != nil {
		return err
	}
	m.dropEndedPauseHold()
	if m.wake != nil || !m.canRefreshForNotice() {
		return nil
	}
	if _, held := m.pauseHolds(); held {
		return nil
	}
	if stillOwed, err := notice.stands(ctx); err != nil || !stillOwed {
		return err
	}
	if available, err := m.pluginRefreshAvailable(ctx, notice.floor); err != nil || !available {
		return err
	}
	return m.relaunchPlugin(ctx, WakeLaunch, "notice", notice)
}

func (m *Machine) canRefreshForNotice() bool {
	return m.claim.Locator != nil && m.held == nil && !m.processGone && SaidReady(m.claim.State) &&
		m.claim.State != StateWorking && m.send == nil && !m.awaitsResult()
}

type noticePluginRefresh struct {
	floor  int
	stands func(context.Context) (bool, error)
	envoy  NoticeRegistration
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
	return SaidReady(c.State) && c.pluginWorkNeedsRefresh()
}

func (c Claim) pluginWorkNeedsRefresh() bool {
	p := c.Pending
	return HoldsWork(p) && p.ConfirmedAt.IsZero() && c.NeedsPluginContract(p.MinPluginContract)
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

// PluginContractUnavailable refuses a send without taking its pending work away.
type PluginContractUnavailable struct {
	Registered, Required int
	Cause                error
	// InstallUnknown means a failed read did not establish whether the launcher can install.
	InstallUnknown bool
}

func (e *PluginContractUnavailable) Error() string {
	return fmt.Sprintf("plugin registered contract %d; the pending work requires contract %d: %v", e.Registered, e.Required, e.Cause)
}

func (e *PluginContractUnavailable) Unwrap() error { return e.Cause }

// holdStaleRelaunch asks the turn-end decision to check remaining work before
// it replaces the process. The cause is the pass that found it.
func (m *Machine) holdStaleRelaunch(trigger string) {
	if m.staleRelaunch == nil {
		m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end",
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
			"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	}
	m.staleRelaunch = &trigger
}

// relaunchStale replaces the claim's process now, onto this daemon's plugin: the one act of the
// stale-plugin lane, for a claim no turn is running on. Its callers are refreshPlugin, for a
// ready or idle claim holding work above its contract, including one whose turn has just ended,
// and relaunchForStaleTask, for an idle or ready claim a task is waiting for. No registration
// raises it (R43). trigger names what found the claim ("boot", "sweep", "task"), for the line it
// logs.
//
// kind is the wake kind the launch waits under: WakePluginRefresh for the lane's own relaunches,
// refreshPlugin's, and WakeLaunch for the relaunch of a task, which is
// one claim's own launch. It is carried on the relaunch's intent rather than passed down the
// launch path, because the launch path is every launch's (relaunchMarked, markPluginRelaunch,
// reserveWake).
//
// The relaunch marks the claim where its launch starts the process that replaces the stale one
// (relaunchMarked, launchNow), which is what keeps a replacement that still registers below the
// work's floor from being relaunched again for that work (Claim.PluginRelaunchSpent). A
// registration of the old process that arrives while that launch still waits its turn meets no
// mark of this relaunch and raises nothing either.
func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	return m.relaunchPlugin(ctx, kind, trigger, nil)
}

func (m *Machine) relaunchPlugin(ctx context.Context, kind WakeKind, trigger string, notice *noticePluginRefresh) error {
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
	return m.relaunchMarked(ctx, kind, "the process on another plugin contract is replaced mid-turn", notice)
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
// lets a replacement that still registers below the work's floor be read as a relaunch already
// spent on that work (Claim.PluginRelaunchSpent). That is why nothing of the claim is written here.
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
func (m *Machine) relaunchMarked(ctx context.Context, kind WakeKind, interruption string, notice *noticePluginRefresh) error {
	m.markPluginRelaunch(kind)
	m.pluginRelaunch.notice = notice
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
	notice   *noticePluginRefresh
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
// PluginRelaunchFor names the contract that relaunch was made for, which is what lets a
// replacement that still registers below the work's floor be read as a relaunch already spent on
// that work (Claim.PluginRelaunchSpent). Its one caller is launchNow, before the write that records the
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
		if intent.notice != nil {
			m.claim.Start.MinPluginContract = max(m.claim.Start.MinPluginContract, intent.notice.floor)
		}
	}
}

// refreshStalePlugin is the StalePlugin event's row, for the four states a claim's relaunched
// process can run in: the event's own Trigger (boot or sweep) names the pass that posted it
// (refreshPlugin).
func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	return m.refreshPlugin(ctx, ev.(StalePlugin).Trigger)
}

// gatePluginTask returns true when this process cannot take the marked delivery.
// A replacement is decided through the same machine queue as any other launch.
func (m *Machine) gatePluginTask(ctx context.Context, p Delivery) (bool, error) {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return false, nil
	}
	canRefresh, err := m.pluginRefreshAvailable(ctx, p.MinPluginContract)
	if canRefresh && err == nil {
		m.raiseStaleTaskRelaunch()
	}
	return true, err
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
		m.finishGoroutine()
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

// pluginRefreshAtWake rechecks the work which reserved the turn before ending a process.
func (m *Machine) pluginRefreshAtWake(ctx context.Context, intent *pluginIntent) (string, error) {
	// A retry of this launch can hold a wake with no process yet to register.
	retrying := m.launchRecordsNoProcess()
	var floor int
	if notice := intent.notice; notice != nil {
		floor = notice.floor
		needsRefresh := m.claim.NeedsPluginContract(floor)
		if notice.envoy != (NoticeRegistration{}) {
			needsRefresh = retrying || m.noticeRegistration() == notice.envoy
		}
		if (!retrying && !m.canRefreshForNotice()) || !needsRefresh {
			return "supervise: this plugin refresh is dropped: the claim is busy or its registration no longer needs a replacement", nil
		}
		holds, err := notice.stands(ctx)
		if err != nil {
			return "", err
		}
		if !holds {
			return "supervise: this plugin refresh is dropped: its notice is no longer owed", nil
		}
	} else {
		if !m.claim.pluginWorkNeedsRefresh() || (m.claim.State != StateReady && m.claim.State != StateIdle && !retrying) {
			return "supervise: this plugin refresh is dropped: the claim is in a turn or no longer needs a replacement for its work", nil
		}
		holds, err := m.pendingWorkHolds(ctx)
		if err != nil {
			return "", err
		}
		if !holds {
			return "supervise: this stale-plugin refresh is dropped because its claim no longer owes work", nil
		}
		floor = m.claim.Pending.MinPluginContract
	}
	available, err := m.pluginRefreshAvailable(ctx, floor)
	if err != nil {
		return err.Error(), nil
	}
	if !available {
		return "supervise: this plugin refresh is dropped: a qualifying plugin is not available", nil
	}
	return "", nil
}

// pluginRefreshAvailable checks whether this daemon can install a plugin that meets
// the floor. A pod replacement already in progress can supply it instead. A relaunch onto this
// daemon's plugin that already ran for the work and came up below it raises no second one
// (Claim.PluginRelaunchSpent).
func (m *Machine) pluginRefreshAvailable(ctx context.Context, floor int) (bool, error) {
	if m.claim.UpdateRound != "" {
		return false, nil
	}
	unavailable := func(why error) (bool, error) {
		return false, &PluginContractUnavailable{Registered: m.claim.PluginContract, Required: floor, Cause: why}
	}
	// A recorded launch can fail before it starts a process. Retrying that launch does
	// not spend another replacement for the work.
	if !m.launchRecordsNoProcess() && m.claim.PluginRelaunchSpent(m.deps.PluginContract) {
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
		return false, &PluginContractUnavailable{Registered: m.claim.PluginContract, Required: floor, Cause: err, InstallUnknown: true}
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
