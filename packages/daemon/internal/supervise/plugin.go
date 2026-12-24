package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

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
	if canRefresh, err := m.pluginRefreshAvailable(m.claim.Pending.MinPluginContract); err != nil || !canRefresh {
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

func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	if err := m.checkLaunch(ctx); err != nil {
		return err
	}
	m.log.Warn("supervise: the process speaks another plugin contract; relaunching it onto the current plugin",
		"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
		"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	return m.relaunchMarked(ctx, kind, "the process on another plugin contract is replaced mid-turn")
}

func (m *Machine) relaunchMarked(ctx context.Context, kind WakeKind, interruption string) error {
	m.markPluginRelaunch(kind)
	_, err := m.replaceProcess(ctx, interruption, ordinaryEnd, endStalePlugin)
	return err
}

type pluginIntent struct {
	contract int
	kind     WakeKind
}

func (i *pluginIntent) waitsUnder() WakeKind {
	if i == nil {
		return WakeLaunch
	}
	return i.kind
}

func (m *Machine) markPluginRelaunch(kind WakeKind) {
	m.pluginRelaunch = &pluginIntent{contract: m.deps.PluginContract, kind: kind}
}

func (m *Machine) takePluginRelaunch() *pluginIntent {
	intent := m.pluginRelaunch
	m.pluginRelaunch = nil
	return intent
}

func (m *Machine) holdPluginRelaunch(intent *pluginIntent) {
	m.pluginRelaunch = intent
}

func (m *Machine) dropPluginIntent() {
	m.pluginRelaunch = nil
}

func (m *Machine) commitPluginRelaunch() {
	if intent := m.takePluginRelaunch(); intent != nil {
		m.claim.PluginRelaunchFor = intent.contract
	}
}

func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	return m.refreshPlugin(ctx, ev.(StalePlugin).Trigger)
}

func (m *Machine) gatePluginTask(p Delivery) (bool, error) {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return false, nil
	}
	canRefresh, err := m.pluginRefreshAvailable(p.MinPluginContract)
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
	return m.gatePluginTask(p)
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
	if canRefresh, err := m.pluginRefreshAvailable(p.MinPluginContract); err != nil || !canRefresh {
		return err
	}
	return m.relaunchStale(ctx, WakeLaunch, "task")
}

func (m *Machine) refreshOverturned() bool {
	return !m.claim.PluginRefreshWanted() || m.claim.State == StateWorking
}

func (m *Machine) pluginRefreshAvailable(floor int) (bool, error) {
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
	if !InstallsPlugin(m.claim, m.deps.NoPluginInstall) {
		return unavailable(errors.New("the claim's launch installs no plugin"))
	}
	return true, nil
}

func InstallsPlugin(c Claim, noPluginInstall func(Claim) bool) bool {
	return noPluginInstall == nil || !noPluginInstall(c)
}
