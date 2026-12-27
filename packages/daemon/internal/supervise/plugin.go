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

func (m *Machine) commitPluginRelaunch() {
	if intent := m.takePluginRelaunch(); intent != nil {
		m.claim.PluginRelaunchFor = intent.contract
	}
}

func refreshStalePlugin(m *Machine, ctx context.Context, ev Event) error {
	stale := ev.(StalePlugin)
	if stale.HoldOnly {
		if m.claim.State == StateWorking && !claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree) {
			m.holdStaleRelaunch(stale.Trigger)
		}
		return nil
	}
	return m.refreshPlugin(ctx, stale.Trigger, stale.Credit)
}

func (m *Machine) staleReplacementOverturned(ctx context.Context) bool {
	if m.claim.PluginContract == m.deps.PluginContract || m.claim.State == StateWorking {
		m.log.Info("supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass",
			"state", m.claim.State, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract)
		return true
	}
	return m.holdsReplacement(ctx, "wake")
}

func (m *Machine) registrationProofMatches(proof *RegistrationProof) bool {
	if proof.Generation != m.claim.Generation || m.claim.Locator == nil ||
		proof.Incarnation != m.claim.Locator.Incarnation {
		return false
	}
	return proof.Connection == nil || m.sameProofConn(proof.Connection, proof.Sequence)
}

func (m *Machine) staleRegistration(ctx context.Context, got int, reregistration, refreshUnordered bool) error {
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
	if reregistration && !m.initialRelaunchWaits() {
		if refreshUnordered && !claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree) {
			if m.claim.State == StateWorking {
				m.holdStaleRelaunch("registration")
			}
			return nil
		}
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

func (m *Machine) initialRelaunchWaits() bool {
	return m.claim.State == StateRegistered && m.launchWaits() && !m.wake.rereadsHold()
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
// controller are never held, a claim in a turn is held for that turn, and a claim whose process is
// already recorded as ended is not held; a read that failed holds;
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

func claimHold(c Claim) (hold RefreshHold, decided bool) {
	switch {
	case c.Locator == nil, claim.IsController(c.Role, c.Issue, c.Tree):
		return HoldNone, true
	case c.State == StateWorking:
		return HoldTurn, true
	case !c.ProcessEndedAt().IsZero():
		return HoldNone, true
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

type loggedHold struct {
	hold       RefreshHold
	generation uint64
}

func (m *Machine) holdsReplacement(ctx context.Context, trigger string) bool {
	hold, decided := claimHold(m.claim)
	var report ActivityReport
	var readErr error
	if !decided {
		report, _, readErr = m.readLaunchActivity(ctx)
		hold = reportHold(m.claim, report, readErr)
	}
	if hold == HoldNone {
		m.loggedHold = loggedHold{}
		return false
	}
	if hold == HoldTurn {
		m.loggedHold = loggedHold{}
		m.holdStaleRelaunch(trigger)
		return true
	}
	current := loggedHold{hold: hold, generation: m.claim.Generation}
	if m.loggedHold == current {
		return true
	}
	m.loggedHold = current
	attrs := []any{"hold", string(hold), "generation", m.claim.Generation, "reportedAt", report.At,
		"lastTurnStart", m.claim.LastTurnStart, "kinds", report.Kinds, "trigger", trigger}
	if readErr != nil {
		attrs = append(attrs, "error", readErr)
	}
	m.log.Info("supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported", attrs...)
	return true
}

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
