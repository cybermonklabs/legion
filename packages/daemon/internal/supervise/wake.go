package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type WakeKind string

const (
	WakeLaunch        WakeKind = "launch"
	WakePluginRefresh WakeKind = "plugin-refresh"
	WakeCatchUp       WakeKind = "catch-up"
	WakeLaunchHeld    WakeKind = "launch-held"
)

func StartsProcess(kind WakeKind) bool {
	return kind == WakeLaunch || kind == WakePluginRefresh || kind == WakeLaunchHeld
}

type WakePace struct {
	Pacer    *wakepace.Pacer
	Interval time.Duration
	Rate     int
	Burst    int
}

type WakeWaiting struct {
	Kind WakeKind
	At   time.Time
}

type WaitingWake struct {
	Claim claim.Token
	Issue string
	Role  claim.Role
	Kind  WakeKind
	At    time.Time
}

type wake struct {
	place         *wakepace.Place
	joined        time.Time
	dueAtJoin     time.Time
	kind          WakeKind
	state         ClaimState
	run           func(context.Context) error
	again         func(context.Context) error
	pluginMark    *pluginIntent
	pause         int64
	deathRelaunch bool
	asked         bool
	paid          bool
	ran           bool
	park          *podHold
	// taskStart marks the wake of a task process start the pacing held (paceTaskStart): its turn asks the
	// roster to start the process (Deps.TaskStartDue), since the roster's pass owns the start.
	taskStart bool
}

func (m *Machine) reserveWake(ctx context.Context, exempt bool, carried *wakepace.Place, run, again func(context.Context) error) error {
	if m.claim.OwedStartSince().IsZero() ||
		(!m.launchMet() && !IsStarting(m.claim.State) && m.claim.ProcessEndedAt().IsZero()) {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = m.deps.Clock.Now(), m.claim.Generation
	}
	kind := m.pluginRelaunch.waitsUnder()
	if pause, holds := m.pauseHolds(); holds {
		return m.pauseGate(ctx, &wake{joined: m.deps.Clock.Now(), kind: kind, state: m.claim.State, run: run, again: again,
			pluginMark: m.takePluginRelaunch()}, pause)
	}
	controller := claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)
	if exempt || !gatePaces(&m.deps, controller) {
		m.wakeRan(kind, false, 0, m.spendKeptPlace(), nil)
		return run(ctx)
	}
	now := m.deps.Clock.Now()
	place := m.placeFor(carried, now)
	if let, out := m.bindWake(place); out {
		m.endKeptPlace()
		if !place.Joined().Waited {
			m.wakeRan(kind, true, let.At.Sub(let.JoinedAt), let, nil)
			return run(ctx)
		}
		ran := &wake{place: place, joined: let.JoinedAt, kind: kind}
		m.wakeQueued(ran, "the wake gate parked this launch, and its turn came before the gate bound it")
		m.wakeRan(kind, true, m.deps.Clock.Now().Sub(ran.joined), let, ran)
		return run(ctx)
	}
	waiting := &wake{place: place, joined: place.JoinedAt(), kind: kind, state: m.claim.State, paid: true, run: run, again: again,
		pluginMark: m.takePluginRelaunch()}
	m.wakeQueued(waiting, "the wake gate parked this launch")
	return m.waitOnMachine(ctx, waiting)
}

// paceTaskStart takes a task process start through the wake pacing that reserveWake gives every other launch:
// an exact task claim's process starts on the roster's path (startTaskProcess), which launchGated leaves.
// When the pacing holds the start, the claim keeps its place as a waiting launch wake, so the state shows it
// with its due time, and the start returns ErrTaskStartPaced; at its turn wakeNow asks the roster again.
func (m *Machine) paceTaskStart() error {
	if m.taskStartLet != nil {
		m.taskStartLet = nil
		return nil
	}
	if w := m.wake; w != nil && w.taskStart {
		return ErrTaskStartPaced
	}
	controller := claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)
	if !gatePaces(&m.deps, controller) || m.deps.TaskStartDue == nil {
		m.wakeRan(WakeLaunch, false, 0, m.spendKeptPlace(), nil)
		return nil
	}
	place := m.placeFor(nil, m.deps.Clock.Now())
	if let, out := m.bindWake(place); out {
		m.endKeptPlace()
		if !place.Joined().Waited {
			m.wakeRan(WakeLaunch, true, let.At.Sub(let.JoinedAt), let, nil)
			return nil
		}
		ran := &wake{place: place, joined: let.JoinedAt, kind: WakeLaunch}
		m.wakeQueued(ran, "the wake gate parked this task process start, and its turn came before the gate bound it")
		m.wakeRan(WakeLaunch, true, m.deps.Clock.Now().Sub(ran.joined), let, ran)
		return nil
	}
	due := m.deps.TaskStartDue
	waiting := &wake{place: place, joined: place.JoinedAt(), kind: WakeLaunch, state: m.claim.State, paid: true, taskStart: true}
	waiting.run = func(context.Context) error {
		due(m.current(), func() { m.taskStartPassed(waiting) })
		return nil
	}
	waiting.again = waiting.run
	m.wakeQueued(waiting, "the wake gate parked this task process start")
	m.wake = waiting
	return ErrTaskStartPaced
}

func (m *Machine) taskStartPassed(let *wake) {
	m.mu.Lock()
	defer m.unlock()
	if m.taskStartLet == let {
		m.pacedRetro = false
	}
}

func (m *Machine) wakeQueued(w *wake, why string) {
	if w.place == nil {
		return
	}
	if logged := m.parkedWake.wake; logged != nil && logged != w {
		m.dropLoggedWake(logged, m.decisionCause())
	}
	joined := w.place.Joined()
	w.dueAtJoin = joined.Due
	turns := joined.Ahead
	first, second := m.deps.WakePace.Pacer.Lengths()
	m.parkedWake = parkedWake{wake: w, kind: w.kind, queue: w.place.Queue(), due: w.dueAtJoin, joined: w.joined}
	m.log.Info("supervise: this launch waits for its turn in the wake pacing; "+why,
		"kind", w.kind, "queue", w.place.Queue().String(), "turnsAhead", turns, "due", w.dueAtJoin,
		"passes", w.place.Passes(), "messageQueue", first, "otherQueue", second,
		"rate", m.deps.WakePace.Rate, "burst", m.deps.WakePace.Burst)
}

type parkedWake struct {
	wake   *wake
	kind   WakeKind
	queue  wakepace.Queue
	due    time.Time
	joined time.Time
}

func (m *Machine) dropLoggedWake(w *wake, cause wakeDropCause) {
	logged := m.parkedWake
	if w == nil || logged.wake != w {
		return
	}
	m.parkedWake = parkedWake{}
	m.log.Info("supervise: the launch waiting for its turn in the wake pacing was dropped; the due time it was given will not come",
		"kind", logged.kind, "queue", logged.queue.String(), "due", logged.due,
		"waited", m.deps.Clock.Now().Sub(logged.joined), "cause", string(cause))
}

type wakeDropCause string

func (m *Machine) decisionCause() wakeDropCause {
	if ev := m.Deciding(); ev != nil {
		return wakeDropCause(kindOf(ev))
	}
	return wakeDropCause(m.section)
}

func (m *Machine) endLoggedWake() {
	if w := m.parkedWake.wake; w != nil && w != m.wake {
		m.dropLoggedWake(w, m.decisionCause())
	}
}

func (m *Machine) spendStart() bool {
	if m.claim.StartOwedSince.IsZero() || m.launchMet() ||
		(IsStarting(m.claim.State) && m.claim.ProcessEndedAt().IsZero()) {
		return false
	}
	m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	return true
}

func (m *Machine) persistSpentStart(ctx context.Context) error {
	token, generation := m.claim.Token, m.claim.Generation
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		stored, found, err := m.deps.Store.ReadClaim(ctx, token)
		if err != nil {
			return false, err
		}
		if !found {
			return m.claim.Over, nil
		}
		if stored.Generation != generation || stored.OwedStartSince().IsZero() {
			return stored.Over, nil
		}
		stored.StartOwedSince, stored.StartOwedGeneration = time.Time{}, 0
		return m.deps.Store.PutClaim(ctx, StoredClaim(stored))
	})
	return m.claimWriteFailed("PutClaim", err)
}

func gatePaces(deps *Deps, controller bool) bool {
	return deps.WakePace.Pacer != nil && !controller
}

func PacedLaunch(deps *Deps, c *Claim) bool {
	controller := claim.IsController(c.Role, c.Issue, c.Tree)
	if _, held := pauseHolding(deps, controller); held {
		return false
	}
	return gatePaces(deps, controller)
}

// waitOnMachine parks a launch in the claim's machine until its wake's turn (or the pause's end). A claim with no
// process is written launching first: the wake timer of a queued claim runs only a task process start that the task
// roster's pass makes (taskStartTurn). So is a claim queued over its ended process, as the death of a task worker's
// process leaves it (taskProcessDied) before the machine makes a start that the roster's pass handed back
// (AnswerTaskStart); left queued, its launch never ran. A claim in another state over an ended process keeps its
// state: the wake timer runs its launch (wakeNow).
func (m *Machine) waitOnMachine(ctx context.Context, waiting *wake) error {
	m.wake = waiting
	if m.claim.Locator == nil {
		m.claim.State = StateLaunching
	} else if waiting.pause == 0 {
		for _, kind := range []TimerKind{TimerBoot, TimerRegistration, TimerProbe, TimerTurn} {
			m.disarm(kind)
		}
	}
	if m.claim.State == StateQueued && !m.claim.ProcessEndedAt().IsZero() {
		m.claim.State = StateLaunching
	}
	return m.persist(ctx)
}

func wakeNow(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	m.wake = nil
	if _, out := waiting.letOut(); out {
		m.endKeptPlace()
	}
	if pause, holds := m.pauseHolds(); holds {
		if waiting.taskStart {
			// The resume asks the task roster for every task issue (daemon/pause.go Resumed), and the start
			// joins the pacing afresh there.
			m.dropLoggedWake(waiting, m.decisionCause())
			return nil
		}
		return m.pauseGate(ctx, waiting, pause)
	}
	return m.runWake(ctx, waiting, true)
}

// taskStartTurn runs the turn of a task process start the pacing held (paceTaskStart). Only that wake waits
// with its claim queued: every other paced wake of a claim with no process, or queued over its ended process, is
// written launching before it waits (waitOnMachine), so a turn that finds no task start wake has nothing to run.
func taskStartTurn(m *Machine, ctx context.Context, ev Event) error {
	if w := m.wake; w == nil || !w.taskStart {
		return nil
	}
	return wakeNow(m, ctx, ev)
}

func (m *Machine) runWake(ctx context.Context, waiting *wake, paced bool) error {
	var let wakepace.Let
	if !paced {
		let = m.spendKeptPlace()
	}
	if waiting.taskStart {
		// The task roster's pass owns the start (startTaskProcess): the turn asks it to start the process, and
		// that start spends the turn rather than joining the pacing again.
		if paced {
			let, _ = waiting.letOut()
		}
		m.taskStartLet = waiting
		m.wakeRan(waiting.kind, paced, m.deps.Clock.Now().Sub(waiting.joined), let, waiting)
		return waiting.run(ctx)
	}
	if waiting.kind == WakePluginRefresh && m.refreshOverturned() {
		m.log.Info("supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass",
			"state", m.claim.State, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract)
		m.watchAgain()
		if m.spendStart() {
			return m.persistSpentStart(ctx)
		}
		return nil
	}
	if StartsProcess(waiting.kind) {
		if err := m.checkLaunch(ctx); err != nil {
			m.dropLoggedWake(waiting, wakeDropCause(err.Error()))
			m.watchAgain()
			return m.relaunchRefused(ctx, waiting.kind, m.retryHolding(waiting.pluginMark, waiting.again), err)
		}
		if m.claim.Locator != nil {
			if err := m.interrupted(ctx, "the process this launch replaces is let go now that its turn has come", ordinaryEnd); err != nil {
				if m.spendStart() {
					return errors.Join(err, m.persistSpentStart(ctx))
				}
				return err
			}
		}
	}
	if !waiting.asked && !m.claim.ProcessEndedAt().IsZero() {
		if ended, err := m.endWhileChildrenWait(ctx); ended {
			return err
		}
	}
	if left, err := m.startLeftWhileParked(ctx, waiting.kind, m.retryHolding(waiting.pluginMark, waiting.again)); left {
		return err
	}
	m.holdPluginRelaunch(waiting.pluginMark)
	if !waiting.ran {
		if paced {
			let, _ = waiting.letOut()
		}
		m.wakeRan(waiting.kind, paced, m.deps.Clock.Now().Sub(waiting.joined), let, waiting)
	}
	return waiting.run(ctx)
}

func (m *Machine) retryHolding(intent *pluginIntent, again func(context.Context) error) func(context.Context) error {
	if again == nil || intent == nil {
		return again
	}
	return func(ctx context.Context) error {
		m.holdPluginRelaunch(intent)
		return again(ctx)
	}
}

const messageLate = 45 * time.Minute

func (m *Machine) wakeRan(kind WakeKind, paced bool, waitedFor time.Duration, let wakepace.Let, w *wake) {
	late := !let.At.IsZero() && m.claim.MessageMarked() && let.At.Sub(m.claim.MessageMarkAt) > messageLate
	level := slog.LevelInfo
	if late {
		level = slog.LevelWarn
	}
	var due time.Time
	var passed, left int
	if w != nil {
		due = w.dueAtJoin
		if w.place != nil {
			passed, left = w.place.Waited()
		}
		if m.parkedWake.wake == w {
			m.parkedWake = parkedWake{}
		}
	}
	m.log.Log(context.Background(), level, WakeRanMessage,
		WakeRanFields(kind, paced, waitedFor, let, wakeReason(&m.claim), late, m.deps.WakePace.Rate, m.deps.WakePace.Burst,
			WakeWait{DueAtJoin: due, PassedBy: passed, LeftAhead: left, RanAt: m.deps.Clock.Now()})...)
}

func (m *Machine) spendKeptPlace() wakepace.Let {
	var let wakepace.Let
	if kept := m.keptPlace; !kept.IsZero() {
		let.KeptPlace, let.JoinedAt = true, kept.JoinedAt
	}
	m.keptPlace = wakepace.KeptPlace{}
	m.claim.WakePlace = nil
	return let
}

const WakeRanMessage = "supervise: wake ran"

func WakeRanFields(kind WakeKind, paced bool, waitedFor time.Duration, let wakepace.Let, reason WakeReason, lateForMessage bool,
	rate, burst int, wait WakeWait,
) []any {
	fields := []any{"kind", kind, "waited", waitedFor > 0}
	if waitedFor > 0 {
		fields = append(fields, "waitedFor", waitedFor)
	}
	fields = append(fields, "paced", paced)
	if !let.At.IsZero() {
		fields = append(fields, "queue", let.Queue.String(), "turnsWaited", let.Turns, "letOutAt", let.At)
		if let.Queue == wakepace.First && reason != "" {
			fields = append(fields, "reason", string(reason))
		}
	}
	if let.KeptPlace {
		fields = append(fields, "keptPlace", true)
	}
	if !let.JoinedAt.IsZero() {
		fields = append(fields, "joinedAt", let.JoinedAt)
	}
	if !wait.DueAtJoin.IsZero() {
		fields = append(fields, "dueAtJoin", wait.DueAtJoin, "passedBy", wait.PassedBy, "leftAhead", wait.LeftAhead,
			"laterThanDue", wait.RanAt.Sub(wait.DueAtJoin))
	}
	if late := wait.turnLate(let); rate > 0 && late > time.Minute/time.Duration(rate) {
		fields = append(fields, "turnLate", late)
	}
	if lateForMessage {
		fields = append(fields, "lateForMessage", true)
	}
	return append(fields, "rate", rate, "burst", burst)
}

type WakeWait struct {
	DueAtJoin           time.Time
	PassedBy, LeftAhead int
	RanAt               time.Time
}

func (w WakeWait) turnLate(let wakepace.Let) time.Duration {
	if let.At.IsZero() {
		return 0
	}
	return let.Late + max(w.RanAt.Sub(let.At), 0)
}

func (m *Machine) dropWakeFor(ev Event) *wake {
	if m.wake == nil || m.wake.park != nil || m.wake.taskStart || m.claim.Locator != nil || !dropsWaitingWake(ev) {
		return nil
	}
	dropped := m.wake
	if _, released := dropped.letOut(); released {
		m.endKeptPlace()
	}
	request, _ := requestName(ev)
	m.log.Info("supervise: a request that does not wait reached a claim the wake pacing holds over no process; dropping the wake",
		"request", request, "kind", dropped.kind, "due", dropped.due(), "state", dropped.state)
	m.claim.State = dropped.state
	if _, fresh := ev.(RequestFreshSession); fresh {
		m.keepWakePlace()
	}
	m.detachWake()
	m.wake = nil
	return dropped
}

func (m *Machine) dropOutlivedRelaunch() {
	waiting := m.wake
	m.log.Info("supervise: a report found running the process a death's relaunch waits to replace; the death is over, so the relaunch is dropped and the process kept",
		"kind", waiting.kind, "due", waiting.due(), "pause", waiting.pause, "state", m.claim.State)
	m.disarm(TimerWake)
	m.disarm(TimerPause)
	m.wake = nil
	m.spendStart()
	if !slices.Contains(unready, m.claim.State) {
		m.claim.Budgets.LaunchFailures = 0
		m.clearLaunchFailures()
	}
	if m.claim.PendingCause == CauseDied && Charges(m.processOutcome(runtime.OutcomeProcessDied)) {
		m.claim.PendingCause = ""
	}
	m.watchAgain()
}

func (m *Machine) runParkedLaunchNow(ctx context.Context, ev Event) error {
	if !operatorDelivery(ev) || !m.launchWaits() || m.wake.pause != 0 || m.claim.Locator == nil {
		return nil
	}
	if r, ok := table[key{m.claim.State, kindOf(ev)}]; !ok || r.act == nil {
		return nil
	}
	if pending := m.claim.Pending; pending != nil {
		owed, attempt := pending.ID, pending.ProviderErrorRetries
		replaced, err := m.replaceOwedTask(ctx)
		if err != nil || !replaced {
			return err
		}
		if relaunchTask(owed) {
			m.log.Info("supervise: the operator's task replaces the daemon's delivery of the relaunch's record, and the launch parked over the claim's process runs for it",
				"replaced", owed)
		} else {
			m.log.Info("supervise: the operator's task replaces the one a provider error took back, and the launch parked over the claim's process runs for it",
				"owed", owed, "attempt", attempt)
		}
	}
	waiting := m.wake
	due := waiting.due()
	m.wake = nil
	waiting.asked = true
	m.disarm(TimerWake)
	m.log.Info("supervise: an operator's task reached a claim whose paced launch waits over the process it replaces; that launch runs now and the task goes to the process it starts",
		"kind", waiting.kind, "due", due, "state", m.claim.State)
	return m.runWake(ctx, waiting, false)
}

func (m *Machine) runDroppedLaunchForRetry(ctx context.Context, ev Event, dropped *wake) (ran bool, err error) {
	if asked, retry := ev.(RequestAskedRetry); !retry || asked.By != AskedByOperator || dropped == nil {
		return false, nil
	}
	if _, paused := m.pauseHolds(); paused {
		return false, nil
	}
	if dropped.pause != 0 {
		dropped.pause = 0
		m.disarm(TimerPause)
	}
	m.log.Info("supervise: an operator's retry reached a claim whose paced launch waits over no process; that launch runs now",
		"kind", dropped.kind, "due", dropped.due(), "state", dropped.state)
	dropped.leave()
	m.claim.State, m.claim.Start, dropped.asked = StateLaunching, StartWork{}, true
	return true, m.runWake(ctx, dropped, false)
}

func (m *Machine) reparkWake(ctx context.Context, dropped *wake) {
	if dropped == nil {
		return
	}
	if m.wake != nil || m.claim.Locator != nil || m.claim.State != dropped.state {
		dropped.leave()
		return
	}
	m.log.Info("supervise: the request launched nothing; the wake the pacing holds keeps its place",
		"kind", dropped.kind, "due", dropped.due(), "state", dropped.state, "pause", dropped.pause)
	var err error
	if dropped.pause != 0 {
		err = m.pauseGate(ctx, dropped, dropped.pause)
	} else {
		m.rebindWake(dropped.place)
		err = m.waitOnMachine(ctx, dropped)
	}
	if err != nil {
		m.log.Warn("supervise: the wake that keeps its place could not be written; it waits in memory alone",
			"kind", dropped.kind, "due", dropped.due(), "error", err)
	}
}

func dropsWaitingWake(ev Event) bool {
	return operatorDelivery(ev) || exemptWake(ev)
}

func operatorDelivery(ev Event) bool {
	deliver, ok := ev.(RequestDeliver)
	return ok && deliver.ID == ""
}

func exemptWake(ev Event) bool {
	switch ev := ev.(type) {
	case RequestSpawn:
		return ev.Exempt
	case RequestFreshSession:
		return ev.By == AskedByOperator
	case RequestAskedRetry:
		return ev.By == AskedByOperator
	}
	return false
}
