package supervise

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// refreshPlugin relaunches a process on another plugin contract onto the current one. The
// stale-plugin lane asks it only for a claim that owes work its process has not taken
// (PluginWorkOwed), and a process in a turn, a controller's too, moves only once that turn ends.
func (m *Machine) refreshPlugin(ctx context.Context, trigger string, credit *RefreshCredit) error {
	if credit != nil {
		if m.refreshCredit != nil {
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
	if m.claim.State == StateWorking {
		return m.holdStaleRelaunch(ctx, trigger)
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

// PluginWorkOwed says whether c holds work its process has not taken yet. Only such work moves a
// process on another plugin contract to the current one: a new contract alone, the end of a turn
// or a declared wait leaves the process running.
func PluginWorkOwed(c Claim) bool {
	return HoldsTask(c.Pending) && c.Pending.ConfirmedAt.IsZero()
}

type heldPluginRefresh struct {
	trigger  string
	since    time.Time
	recorded bool
}

func (m *Machine) holdStaleRelaunch(ctx context.Context, trigger string) error {
	if m.staleRelaunch == nil {
		m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end",
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
			"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
		m.staleRelaunch = &heldPluginRefresh{since: m.deps.Clock.Now().UTC()}
	}
	held := m.staleRelaunch
	held.trigger = trigger
	if held.recorded || m.deps.RefreshHeld == nil {
		return nil
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	if err := m.deps.RefreshHeld(writing, m.current(), m.deps.PluginContract, held.since); err != nil {
		return err
	}
	held.recorded = true
	return nil
}

func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	if task, err := m.taskProcessHeld(ctx); task || err != nil {
		if err != nil {
			return err
		}
		if err := m.endTaskProcessForRecovery(ctx, endStalePlugin); err != nil {
			return err
		}
		m.claim.PluginRelaunchFor = m.deps.PluginContract
		return m.queueEndedTaskProcess(ctx)
	}
	if err := m.checkLaunch(ctx); err != nil {
		return err
	}
	m.log.Warn("supervise: the process speaks another plugin contract; relaunching it onto the current plugin",
		"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
		"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	return m.relaunchMarked(ctx, kind, "the process on another plugin contract is replaced mid-turn")
}

// relaunchMarked replaces the claim's process, which the machine made (relaunchStale sends a process that the task
// roster holds back to the roster), and relaunches the claim onto the current plugin. An exact task claim that holds no
// task of its own relaunches past the task gate, as after a failed process (relaunchFailed): the gate asks the roster for
// nothing for a relaunch that nobody asked for, and the roster handed the start of this process to the machine. The
// relaunch charges nothing. Every other claim launches as before.
func (m *Machine) relaunchMarked(ctx context.Context, kind WakeKind, interruption string) error {
	m.markPluginRelaunch(kind)
	_, err := m.replaceProcessBy(ctx, interruption, ordinaryEnd, endStalePlugin, func(ctx context.Context, ending string) error {
		return m.relaunchFailed(ctx, false, nil, ending)
	})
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

func (m *Machine) commitPluginRelaunch() {
	if intent := m.takePluginRelaunch(); intent != nil {
		m.claim.PluginRelaunchFor = intent.contract
	}
}

func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	stale := ev.(StalePlugin)
	return m.refreshPlugin(ctx, stale.Trigger, stale.Credit)
}

func (m *Machine) refreshOverturned() bool {
	return m.claim.PluginContract == m.deps.PluginContract || m.claim.State == StateWorking
}

func (m *Machine) staleRegistration(ctx context.Context, got int) error {
	if got == m.deps.PluginContract {
		return m.endCurrentPluginRound(ctx)
	}
	if !InstallsPlugin(m.claim, m.deps.NoPluginInstall) {
		m.log.Warn("supervise: this claim's launch installs no plugin, so no relaunch can move its contract; the registration stands, and a new image reaches the issue when its pod is next made",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	if !m.deps.PluginRelaunchable {
		m.log.Error(NoPluginSourceMessage,
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", got, "daemonApiVersion", m.deps.PluginContract)
		return nil
	}
	refusal := claim.StalePluginContract(got, m.deps.PluginContract)
	if m.launchWaits() {
		m.log.Info("supervise: a registration on another plugin contract reached a claim whose relaunch waits its turn; that turn replaces this process and nothing is relaunched or charged here",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "due", m.wake.due())
		return refusal
	}
	m.answerEarly(ctx, refusal)
	var err error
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

const staleRelaunchHeldLine = "supervise: a registration on another plugin contract reached a claim whose relaunch the project release holds; nothing is relaunched or charged here"

func StaleRefusesCalls(c Claim, daemonContract int, pluginRelaunchable bool, noPluginInstall func(Claim) bool) bool {
	if !pluginRelaunchable || c.PluginContract == daemonContract || c.UpdateRound != "" {
		return false
	}
	return InstallsPlugin(c, noPluginInstall)
}

func InstallsPlugin(c Claim, noPluginInstall func(Claim) bool) bool {
	return noPluginInstall == nil || !noPluginInstall(c)
}

func (m *Machine) staleRefusesClaim() bool {
	return StaleRefusesCalls(m.claim, m.deps.PluginContract, m.deps.PluginRelaunchable, m.deps.NoPluginInstall)
}

func (c Claim) NeedsPluginContract(floor int) bool {
	return floor > 0 && c.PluginContract < floor
}

type OwnerStepRun struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
}

type storedOwnerStep struct {
	Delivery string       `json:"delivery"`
	Step     OwnerStepRun `json:"step"`
}

func OwnerStepColumn(d Delivery) ([]byte, error) {
	if d.OwnerStep == nil {
		return nil, nil
	}
	if d.OwnerStep.Task == "" || d.OwnerStep.Kind == "" || d.OwnerStep.Starts <= 0 {
		return nil, fmt.Errorf("an owner-step run with no task, no kind or no start: %+v", *d.OwnerStep)
	}
	return json.Marshal(storedOwnerStep{Delivery: d.ID, Step: *d.OwnerStep})
}

func OwnerStepOf(column []byte, id string) (*OwnerStepRun, error) {
	if len(column) == 0 {
		return nil, nil
	}
	var stored storedOwnerStep
	if err := json.Unmarshal(column, &stored); err != nil {
		return nil, fmt.Errorf("decode the delivery's owner-step run: %w", err)
	}
	if stored.Delivery != id {
		return nil, nil
	}
	return &stored.Step, nil
}

func (m *Machine) floorHoldReason(floor int) string {
	if !m.deps.PluginRelaunchable || m.deps.PluginContract < floor {
		return fmt.Sprintf("this daemon installs no Legion plugin of contract %d or later (its configured plugin pair is older, or it installs none), so a relaunch cannot replace the session's plugin; the task waits until the daemon's plugin pair moves to contract %d or later", floor, floor)
	}
	if InstallsPlugin(m.claim, m.deps.NoPluginInstall) {
		return ""
	}
	return fmt.Sprintf("the claim's launch installs no Legion plugin (a Claude Code worker under Kubernetes runs its worker image's own), so a relaunch brings back the same plugin; the task waits until the deployment's runtime.kubernetes.image moves to a worker image whose plugin has contract %d or later", floor)
}

func (m *Machine) gatePluginTask(p Delivery) bool {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return false
	}
	if m.floorHeld == p.ID {
		return true
	}
	m.floorHeld = p.ID
	if why := m.floorHoldReason(p.MinPluginContract); why != "" {
		m.log.Warn("supervise: the pending task needs a newer plugin than this session registered, and no relaunch of this daemon can bring one, so the task stays owed and is not sent",
			"delivery", p.ID, "pluginContract", m.claim.PluginContract, "required", p.MinPluginContract, "why", why)
		return true
	}
	m.log.Info("supervise: a plugin floor holds the pending task back from this session's older plugin; it goes with the relaunch that brings a plugin at the floor",
		"delivery", p.ID, "pluginContract", m.claim.PluginContract, "required", p.MinPluginContract)
	return true
}

func (m *Machine) RaisePluginFloor(ctx context.Context, floor int, delivery string) error {
	if err := m.lockWithin(ctx); err != nil {
		return err
	}
	defer m.unlock()
	m.section = "RaisePluginFloor"
	if err := m.rereadWait(); err != nil {
		return err
	}
	p := m.claim.Pending
	if p == nil || p.ID != delivery || !p.ConfirmedAt.IsZero() || p.Phase == "" || p.NewsOnly ||
		p.MinPluginContract >= floor || !m.claim.NeedsPluginContract(floor) {
		return nil
	}
	stands, err := m.stepStands(ctx, *p)
	if err != nil || !stands {
		return err
	}
	raised := *p
	raised.MinPluginContract = floor
	m.claim.Pending = &raised
	if err := m.putPending(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) lockWithin(ctx context.Context) error {
	if m.mu.TryLock() {
		return nil
	}
	locked, abandoned := make(chan struct{}), make(chan struct{})
	go func() {
		m.mu.Lock()
		select {
		case locked <- struct{}{}:
		case <-abandoned:
			m.mu.Unlock()
		}
	}()
	select {
	case <-locked:
		return nil
	case <-ctx.Done():
		close(abandoned)
		return ctx.Err()
	}
}

const NoPluginSourceMessage = "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto; set runtime.kubernetes.plugins"
