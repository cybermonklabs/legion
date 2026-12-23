package supervise

import (
	"context"
	"encoding/json"
	"fmt"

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

// NeedsPluginContract is whether the plugin contract this claim's session registered is below
// floor, the plugin contract a task needs (Delivery.MinPluginContract); a floor of zero is work
// any plugin takes.
func (c Claim) NeedsPluginContract(floor int) bool {
	return floor > 0 && c.PluginContract < floor
}

// OwnerStepRun names one run of an acceptance's owner step: the place of the step in its task and
// the count of starts of that place that began the run. A task carrying it (Delivery.OwnerStep) is
// the boot's start of that owner step for an architect on an older plugin. record.NoticeStep, the
// run an owner-step notice names, is defined as this type: record imports this package, so the
// fields are defined here, once.
type OwnerStepRun struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
}

// storedOwnerStep is pending_task_deliveries.owner_step
// (20261223015237_delivery_plugin_contract_floor): the run of the acceptance whose owner step the
// delivery carries (Delivery.OwnerStep), under that delivery's id. An earlier daemon can replace
// the row without writing this column, and a run read under another delivery's id is that
// leftover and says nothing. The store writes and reads the column, and record's role-run read
// reads it too, so both decode it here.
type storedOwnerStep struct {
	Delivery string       `json:"delivery"`
	Step     OwnerStepRun `json:"step"`
}

// OwnerStepColumn is d's owner-step run as pending_task_deliveries.owner_step holds it, nil where
// d carries none.
func OwnerStepColumn(d Delivery) ([]byte, error) {
	if d.OwnerStep == nil {
		return nil, nil
	}
	if d.OwnerStep.Task == "" || d.OwnerStep.Kind == "" || d.OwnerStep.Starts <= 0 {
		return nil, fmt.Errorf("an owner-step run with no task, no kind or no start: %+v", *d.OwnerStep)
	}
	return json.Marshal(storedOwnerStep{Delivery: d.ID, Step: *d.OwnerStep})
}

// OwnerStepOf is the owner-step run that column, pending_task_deliveries.owner_step, holds for the
// delivery with id, nil for none: a null column, and one written under another delivery's id.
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

// floorHoldReason says why no relaunch of this daemon can bring the claim's session onto a plugin
// that meets floor, and "" where one can: this daemon can relaunch onto a plugin at all, its own
// plugin meets the floor, and the claim's launch installs one (InstallsPlugin, read under ctx). A
// read of the claim's install that fails is the error.
func (m *Machine) floorHoldReason(ctx context.Context, floor int) (string, error) {
	if !m.deps.PluginRelaunchable || m.deps.PluginContract < floor {
		return fmt.Sprintf("this daemon installs no Legion plugin of contract %d or later (its configured plugin pair is older, or it installs none), so a relaunch cannot replace the session's plugin; the task waits until the daemon's plugin pair moves to contract %d or later", floor, floor), nil
	}
	installs, err := InstallsPlugin(ctx, m.claim, m.deps.NoPluginInstall)
	if err != nil || installs {
		return "", err
	}
	return fmt.Sprintf("the claim's launch installs no Legion plugin (a Claude Code worker under Kubernetes runs its worker image's own), so a relaunch brings back the same plugin; the task waits until the deployment's runtime.kubernetes.image moves to a worker image whose plugin has contract %d or later", floor), nil
}

// gatePluginTask is whether the pending delivery p waits because the claim's session registered
// a plugin contract below the task's floor (Delivery.MinPluginContract, NeedsPluginContract). The
// task is never sent to the older plugin. The floor refuses nothing else: the older plugin's
// registration and its ready are judged as any other's, and the stale-plugin rule still refuses
// the registration of a launch that installs a plugin other than this daemon's
// (staleRegistration). Where this daemon can relaunch the claim onto its own plugin, the
// stale-plugin lane does, since a contract below the floor is not this daemon's (internal/daemon's
// refreshStalePlugins, refreshPlugin), and the task goes at the ready of the process that relaunch
// starts (finishReady). Where no relaunch can move the claim's plugin (floorHoldReason), or the
// read of its install fails, the task stays owed, and one line says why. A claim in an update
// round is judged after the round, since the round's replacement brings the new process.
//
// sendPending asks this before the stale-plugin check (staleRefusesClaim): the floor holds the
// task whatever that check would read, so a floored task pays for no read of the claim's install
// there. The install is read at most once per delivery, within the decision's bound (bounded):
// floorHeld names the delivery already judged, and each later send of it holds the task and reads
// nothing.
func (m *Machine) gatePluginTask(ctx context.Context, p Delivery) bool {
	if !m.claim.NeedsPluginContract(p.MinPluginContract) {
		return false
	}
	if m.floorHeld == p.ID || m.claim.UpdateRound != "" {
		return true
	}
	m.floorHeld = p.ID
	reading, cancel := m.bounded(ctx)
	why, err := m.floorHoldReason(reading, p.MinPluginContract)
	cancel()
	switch {
	case err != nil:
		if ctx.Err() == nil {
			m.log.Warn("supervise: the pending task needs a newer plugin than this session registered, and the read of whether this claim's launch installs a plugin failed, so the task stays owed and is not sent",
				"delivery", p.ID, "pluginContract", m.claim.PluginContract, "required", p.MinPluginContract, "error", err)
		}
	case why != "":
		m.log.Warn("supervise: the pending task needs a newer plugin than this session registered, and no relaunch of this daemon can bring one, so the task stays owed and is not sent",
			"delivery", p.ID, "pluginContract", m.claim.PluginContract, "required", p.MinPluginContract, "why", why)
	}
	return true
}

// RaisePluginFloor gives the claim's pending task delivery, which no turn has confirmed, the
// plugin floor floor, where the session registered a plugin below it and the task carries a lower
// floor: the boot's step for a session still on an older plugin when a release raises the floor
// (internal/daemon's raisePluginFloors). Its next send then waits for a process on a plugin that
// meets the floor (gatePluginTask), and goes with the restart that brings one, rather than to the
// older plugin, which asks the daemon for no task it missed.
//
// Only a task of the step the claim owes now is raised, judged under the machine's lock: the
// delivery the boot read (delivery, its id), still pending; a task of a phase, not news alone;
// and of a step that still stands (stepStands). An operator's task names no phase, and news alone
// is no work of the phase, so neither is what the Legion plugin's ask recovers, and a floor on
// either could keep from a session no relaunch can move (a Claude Code worker under Kubernetes)
// a task its older plugin can take. A claim holding no such task, or whose plugin meets the floor,
// is left as it is.
//
// The machine's lock is taken under ctx (lockWithin): a decision of this machine can hold it
// through a launch try, and the boot's floor pass that calls this must end within its bound. A
// ctx that ends first raises nothing and returns its error; the next boot reads the claim again.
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

// lockWithin takes m's lock, or returns ctx's error where ctx ends first. A waiter that ctx gave up
// on still takes the lock when it frees, and lets it go at once, so the lock is never left held.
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
