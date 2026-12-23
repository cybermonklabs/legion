package supervise

import (
	"context"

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
	refusal := claim.StalePluginContract(got, m.deps.PluginContract)
	if m.launchWaits() {
		m.log.Info("supervise: a registration on another plugin contract reached a claim whose relaunch waits its turn; that turn replaces this process and nothing is relaunched or charged here",
			"pluginContract", got, "daemonApiVersion", m.deps.PluginContract, "due", m.wake.due())
		return refusal
	}
	m.answerEarly(ctx, refusal)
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
// Each caller adds the term that is its own, and neither may copy the other's. internal/api's
// staleClaim adds that the claim is in no turn, because a worker in a turn is served so that it
// can push what that turn holds before the relaunch its end releases (holdStaleRelaunch);
// staleRefusesClaim below adds nothing, because the one place it is asked has answered that
// term already (sendPending). Holding the three shared terms here is what keeps the two from
// drifting apart: drift one way and a task is held back for a claim the API serves, which waits
// for a relaunch nothing is making; drift the other and a task reaches a claim whose every
// `legion` call is refused, which buys a model turn the worker can do nothing in and puts the
// claim in a turn, postponing the very relaunch it is waiting for.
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
