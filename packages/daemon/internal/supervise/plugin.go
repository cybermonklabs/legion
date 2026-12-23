package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const PodUpdateContract = 46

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
	controller := claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)
	if m.claim.State == StateWorking && !controller {
		m.holdStaleRelaunch(trigger)
		return nil
	}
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

func (m *Machine) holdStaleRelaunch(trigger string) {
	if m.staleRelaunch == nil {
		m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end",
			"incarnation", m.claim.Locator.Incarnation, "pluginContract", m.claim.PluginContract,
			"daemonApiVersion", m.deps.PluginContract, "trigger", trigger)
	}
	m.staleRelaunch = &trigger
}

func (m *Machine) relaunchStale(ctx context.Context, kind WakeKind, trigger string) error {
	if m.held == nil {
		if err := m.checkLaunch(ctx); err != nil {
			return err
		}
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
		m.log.Warn("supervise: this claim's launch installs no plugin, so no relaunch can move its contract; the registration stands, and the pod its issue gets after its idle release brings the new image",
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

const NoPluginSourceMessage = "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto; set runtime.kubernetes.plugins"
