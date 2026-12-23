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

// WakeKind is which of the daemon's paced lanes a wake is in, and the whole of what the line that
// wake writes says it was (wakeRan, WakeRanFields). The first three below are every lane the
// daemon has named — `launch`, `plugin-refresh` and `catch-up` — and each of them draws from the
// one limiter the daemon builds (internal/wakepace, openSupervision in internal/daemon), because
// what an Anthropic organization's per-minute uncached-input cap counts is the context a woken
// session reads, not whether the daemon started a process for it. The fourth, `launch-held`, is a
// launch held out of that limiter for its claim's failed launches, which the claim's view names so
// a reader sees that launch wait, and which the state's wakes waiting do not list (WakeLaunchHeld).
//
// Two of the three start a role process and are held in the claim's own machine: the launch every
// other decision of this package raises, and the relaunch the stale-plugin refresh lane raises,
// which is a launch in every step it takes and is told apart so that a reader of the daemon's
// state can tell the refresh of a fleet from the work that refresh is holding up
// (dispatch://INFRA-2712 R4). That is why no decision about starting a process reads a kind: one
// that means "this wake starts a process" asks StartsProcess, which both answer. A kind is written
// into the view a reader of every claim takes and into the lines the machine writes of a wake
// (WakeWaiting, wakeRan), and the reads of it that decide something are the refresh lane's own:
// the lane's wake re-reads its claim before it relaunches it (runWake, refreshOverturned), a
// machine keeps the lane's refresh credit while its wake or its retry is of the lane's kind
// (laneLaunchOwed), and the daemon's refresh pass counts the lane's wakes in the views to correct
// the gate (internal/daemon's parkedWakes, RefreshGate.Correct). The third is the outbox's own —
// a catch-up waits on its durable row rather than in a machine, and no machine parks one.
//
// They are one named type rather than loose strings so that a misspelt kind does not compile and
// a fourth lane is found by the compiler in every place a kind travels — the machine's own wake,
// the view a reader of every claim takes (WakeWaiting, WaitingWake) and the daemon's state
// (api.WakeWaiting) — rather than by grep. The wire stays a plain string, and the operator API's
// schema keeps it unconstrained (contracts' legionWakeWaiting), so a plugin reads a kind a later
// daemon adds.
type WakeKind string

const (
	// WakeLaunch is a role process this package starts: the launch a spawn, a resume, a retry or
	// a relaunch raises, which lets the claim's previous process go at its turn (launchNow,
	// wakeNow). Every launch carries it but one, the relaunch the stale-plugin refresh lane
	// raises (WakePluginRefresh). The relaunch a stale registration raises keeps this kind: that
	// is one claim's own launch, answering the registration in front of it, rather than the lane
	// the gate bounds over a whole fleet (staleRegistration, relaunchStale, RefreshGate).
	WakeLaunch WakeKind = "launch"
	// WakePluginRefresh is the relaunch the stale-plugin refresh lane raises: a process found
	// speaking a plugin contract this daemon does not, replaced onto this daemon's plugin at one
	// paced wake (refreshPlugin, relaunchStale). It starts a process exactly as a launch does —
	// it is a launch, reserved at the same gate, and every decision that asks whether a wake
	// starts a process answers the same of both (StartsProcess) — and it is a kind of its own
	// for one reader: an operator reading `GET /legion/v1/state` through a plugin wave tells the
	// lane's wakes from the launches that start a tree's work by it, which no reading of the
	// wave of 2026-11-10 could do while the two were one kind (dispatch://INFRA-2712 R4).
	WakePluginRefresh WakeKind = "plugin-refresh"
	// WakeCatchUp is the notice a start row writes to an architect already running in place of a
	// launch, which waits on its own durable row rather than in a machine and is run by the
	// daemon's outbox (internal/daemon's wakeRan, the workflow's claimReady). No machine reserves
	// one, and it is the one kind here that starts no process; it is declared beside the other
	// two so that the daemon's lanes are named in one place.
	WakeCatchUp WakeKind = "catch-up"
	// WakeLaunchHeld is no lane of the pacing: it is a launch the daemon holds out of the pacing
	// because its claim's launches failed launch_failure_limit times within the hour
	// (waitOutLaunchFailures). No machine parks a wake of it; the view
	// names it for the claim the hold waits over (publish), with the moment the hold ends, which
	// is the moment its launch is raised again and no estimate of the pacing's, so a reader of the
	// state is told on the claim's own view that the claim waits and until when, where it would
	// otherwise read a launching claim with no wake and no reason. The state's list of the wakes
	// the pacing holds leaves it out (api.PacedWakes): it takes no turn, and a role that fails at
	// every start would keep that list from emptying. The launch it holds starts a process
	// (StartsProcess), so a delivery the daemon's outbox holds for that launch waits for its end as
	// it waits for a paced turn (internal/daemon's wakeForDelivery).
	WakeLaunchHeld WakeKind = "launch-held"
)

// StartsProcess is whether a wake of this kind brings a role process up: the launch, the
// stale-plugin refresh's relaunch and the launch held for its claim's failed launches, and not
// the outbox's catch-up, which wakes a session that is
// already running. It is the question every decision about a waiting wake really asks, and each
// of them asks it here rather than naming a kind — the delivery held back from a process a wake
// is about to let go (sendPending), the observations and the probe that wake stands in for
// (judge, probe), the compaction refused for it (compactStart), the held suspension it ends
// (wakeNow), the lifecycle recheck and the turn take-back its run makes (runWake), the parked
// launch an operator's own delivery runs at once (runParkedLaunchNow), the second relaunch a
// stale registration does not raise over it (staleRegistration), the launch in flight the
// operator API reports of a claim (api's relaunchWaits) and the launch a delivery of the daemon's
// outbox waits for (internal/daemon's wakeForDelivery). Most of them reach it through
// launchWaits, which is this question asked of the wake a machine holds. A lane added later
// decides every one of them by answering this, in one place, rather than by being added to a
// list of kinds in each.
//
// It is exported for those last two readers, which are in internal/api and internal/daemon;
// nothing outside this package writes a kind.
func StartsProcess(kind WakeKind) bool {
	return kind == WakeLaunch || kind == WakePluginRefresh || kind == WakeLaunchHeld
}

// WakePace is the pace the daemon lets the wakes it causes out at — in this package, every role
// process a launch starts (reserveWake). A restart or a plugin wave wakes every claim at once,
// and the sessions those wakes start read their context in the minute that follows, which is what
// pushes an Anthropic organization over its per-minute uncached-input cap. The parts travel
// together because they are read together: the pacer decides when a launch runs, the interval
// how long after its let-out a place its caller took may reach the gate and still run at once,
// and the rate and the burst are what the line that launch writes says it was held to (wakeRan).
type WakePace struct {
	Pacer    *wakepace.Pacer
	Interval time.Duration
	Rate     int
	Burst    int
}

// WakeWaiting is a machine's waiting wake as its view names it: what kind of wake it is (WakeLaunch
// or WakePluginRefresh, the two kinds a machine parks) and the pacing's estimate of the moment it
// lets the wake's place out, as its queues stand (wakepace.Place.Estimate, read from the pacer when
// the view is read, Machine.View). A waiting wake holds a place and no moment. A change to the
// queues or to the pace can move that moment earlier or later, so two reads of one wake can name
// two moments: for example, a wake ahead of it in its own queue that leaves moves it earlier, and a
// wake that joins and is let out ahead of it moves it later. It is the memory-only `wake` the
// machine holds, cut down to what a reader outside this package is owed: never the launch itself,
// and never the state the gate found, which only an operator's request that does not wait reads
// (dropWakeFor).
type WakeWaiting struct {
	Kind WakeKind
	At   time.Time
}

// WaitingWake is one claim's waiting wake as the reader of every claim takes it
// (Machine.WaitingWake): the claim the wake will wake, that claim's issue and role, and the kind
// and the moment the view names (WakeWaiting). It is every field the daemon's state names a wake
// by (api.WakesWaitingOf), so that read copies these five and nothing else of the claim.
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
	paid          bool
	ran           bool
	park          *podHold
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
		m.wakeLetOut(let.At)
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
	err := m.writeClaim(ctx, func(ctx context.Context) error {
		stored, found, err := m.deps.Store.ReadClaim(ctx, token)
		if err != nil {
			return err
		}
		if !found || stored.Generation != generation || stored.OwedStartSince().IsZero() {
			return nil
		}
		stored.StartOwedSince, stored.StartOwedGeneration = time.Time{}, 0
		return m.deps.Store.PutClaim(ctx, StoredClaim(stored))
	})
	return m.claimWriteFailed("PutClaim", err)
}

func gatePaces(deps *Deps, controller bool) bool {
	return deps.WakePace.Pacer != nil && !controller
}

// PacedLaunch is whether the wake gate would hold a launch of c that no request exempts, under
// deps: no project pause holds c's launches (PauseHolding) and the gate paces it (gatePaces). It is
// the gate's own rule, read by the one caller that takes places itself, the boot that relaunches
// the launches the previous daemon left waiting (RequestSpawn.Place, internal/daemon's
// launchUnfinished), so that caller takes a place for exactly the launches the gate would have
// taken one for.
func PacedLaunch(deps *Deps, c *Claim) bool {
	controller := claim.IsController(c.Role, c.Issue, c.Tree)
	if _, held := PauseHolding(deps.Paused, controller); held {
		return false
	}
	return gatePaces(deps, controller)
}

func (m *Machine) waitOnMachine(ctx context.Context, waiting *wake) error {
	m.wake = waiting
	if m.claim.Locator != nil {
		for _, kind := range []TimerKind{TimerBoot, TimerRegistration, TimerProbe, TimerTurn} {
			m.disarm(kind)
		}
	} else {
		m.claim.State = StateLaunching
	}
	return m.persist(ctx)
}

func wakeNow(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	m.wake = nil
	if let, out := waiting.letOut(); out {
		m.wakeLetOut(let.At)
	}
	if m.held != nil {
		if !StartsProcess(waiting.kind) {
			m.log.Info("supervise: this claim's wake came due while a suspension waits for its turn to end; the hold keeps that turn and the wake does nothing",
				"kind", waiting.kind, "reason", m.held.Reason, "by", m.held.By)
			return nil
		}
		return m.endHeld(ctx, true, stopOwed)
	}
	if pause, holds := m.pauseHolds(); holds {
		return m.pauseGate(ctx, waiting, pause)
	}
	return m.runWake(ctx, waiting, true)
}

func (m *Machine) runWake(ctx context.Context, waiting *wake, paced bool) error {
	var let wakepace.Let
	if !paced {
		let = m.spendKeptPlace()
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

// WakeRanMessage and WakeRanFields are the shape of that line, for the one wake lane outside this
// package: the catch-up the daemon's outbox runs, whose place in the pacing's queue belongs to its
// outbox row rather than to a machine (the outbox's wakeRan). The shape is the contract — one grep
// over the daemon's log finds every wake of a restart or a plugin wave, whichever lane caused it,
// and a reader counts the wakes of a minute against the rate and the burst each line names — so
// the two lanes compose it here rather than each write their own. A caller with a claim of its
// own, where this package's logger already carries one, prepends it to the fields.
const WakeRanMessage = "supervise: wake ran"

// WakeRanFields is the fields of a wake's line, in order, as wakeRan states them. A wake that
// waited nothing leaves waitedFor out, one no let-out of the pacer's ran — the zero Let, which is
// a wake the pacing did not hold — leaves queue, turnsWaited and letOutAt, the let-out's moment,
// out, and one that did not come late for its message (lateForMessage) leaves that out. reason is
// named only for a place the first queue let out with a current reason; a restored first-queue
// position whose old reason cleared names none. keptPlace is named only for a wake that took the
// position a suspension or stop kept for its launch (wakepace.Let.KeptPlace, spendKeptPlace).
// joinedAt is named wherever the Let records a join (wakepace.Let.JoinedAt): every let-out of the
// pacer's, whose place's original join it is, which neither a mark nor a kept position's return
// moves, and an unpaced run that spent a kept position, whose old place's join it is. A Let that
// records no join — a catch-up's, which the outbox builds from its notice — names none rather than
// a moment it does not know. wait is what the line says of the gap between the due time the wake
// was given and the moment it ran (WakeWait).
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

// WakeWait is what a wake's line says of the gap between the due time its join was given and the
// moment it ran: nothing stores a due time, every read recomputes it,
// and a wake that is passed is passed with nothing written, so the line is the one place a reader
// finds how much later the wait grew than the queues said it would when it began, and why.
//
// The line names DueAtJoin, how much later than it the wake's work started (`laterThanDue`, RanAt
// less DueAtJoin, negative for a wake an operator ran before its turn), and the causes that make up
// the difference, each of which moves a due time with nothing written anywhere else: how many
// wakes went ahead of this one after it joined (`passedBy`), how many waiting ahead of it gave
// their place up (`leftAhead`), and how long after the moment the limiter reserved for its turn
// the work started (`turnLate`): the turn's own lateness (wakepace.Let.Late) and the time from the
// let-out to RanAt, a machine's decision that began late among it. turnLate is named only when it
// is more than one interval of the operator's rate, since a shorter delay is the clock's own grain.
// The rest of the difference is the jitter the limiter drew.
//
// The zero WakeWait is a wake that never waited, or whose lane keeps no due time: the line names
// none of these.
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
	if m.wake == nil || m.wake.park != nil || m.claim.Locator != nil || !dropsWaitingWake(ev) {
		return nil
	}
	dropped := m.wake
	request, _ := requestName(ev)
	m.log.Info("supervise: a request that does not wait reached a claim the wake pacing holds over no process; dropping the wake",
		"request", request, "kind", dropped.kind, "due", dropped.due(), "state", dropped.state)
	m.claim.State = dropped.state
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
	if !operatorDelivery(ev) || !m.launchWaits() || m.wake.pause != 0 || m.claim.Locator == nil || m.held != nil {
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
	m.disarm(TimerWake)
	m.log.Info("supervise: an operator's task reached a claim whose paced launch waits over the process it replaces; that launch runs now and the task goes to the process it starts",
		"kind", waiting.kind, "due", due, "state", m.claim.State)
	m.tellWaitEnded(m.deps.Clock.Now())
	return m.runWake(ctx, waiting, false)
}

func (m *Machine) runDroppedLaunchForRetry(ctx context.Context, ev Event, dropped *wake) (ran bool, err error) {
	if asked, retry := ev.(RequestAskedRetry); !retry || asked.By != SuspendedByOperator || dropped == nil || m.held != nil {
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
	m.claim.State, m.claim.Start = StateLaunching, StartWork{}
	m.tellWaitEnded(m.deps.Clock.Now())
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
	if _, ok := ev.(RequestForgetSession); ok {
		return true
	}
	return operatorDelivery(ev) || exemptWake(ev)
}

func operatorDelivery(ev Event) bool {
	deliver, ok := ev.(RequestDeliver)
	return ok && deliver.ID == "" && !deliver.ResumesNothing
}

func exemptWake(ev Event) bool {
	switch ev := ev.(type) {
	case RequestSpawn:
		return ev.Exempt
	case RequestResume:
		return ev.By == SuspendedByOperator
	case RequestAskedRetry:
		return ev.By == SuspendedByOperator
	}
	return false
}
