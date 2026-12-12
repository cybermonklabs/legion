package supervise

// A wake's place in the pacing's three queues: the queue a paced wake of a claim waits in, a first
// start's or a restart's, and the reason a restart goes ahead (WakeQueue, firstStart, LaunchQueue,
// wakeReason), the place it takes there (placeFor, KeepCarriedPlace), the moves a message mark, a
// sign-off mark and a place the boot took earlier make it (markMessage, markSignOff,
// takeEarlierPlace), of which a mark moves a second-queue place alone and leaves a first start's
// place where it is, the position a suspension or stop keeps for the claim's next launch
// (keepWakePlace), and the binding of the machine's TimerWake to that place (bindWake, placeTimer).
// Whether a launch waits for its place, runs at once or is held by the pause is the wake gate's
// decision, in wake.go (reserveWake, wakeNow).

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// NewPacer is the wake pacer a daemon builds over limiter on clock, the clock its machines keep
// (internal/daemon's run): the pacer reads that clock's now and arms its turns on it (Clock.At),
// so a paced wake comes due on the clock that times everything else of a machine.
func NewPacer(limiter *wakepace.Limiter, clock Clock) *wakepace.Pacer {
	return wakepace.NewPacer(limiter, clock.Now, func(at time.Time, f func()) { clock.At(at, f) })
}

// letOut reports how the pacing let the wake's place out, and false for a wake whose place has not
// been let out or that holds none (wake.place).
func (w *wake) letOut() (wakepace.Let, bool) {
	if w.place == nil {
		return wakepace.Let{}, false
	}
	return w.place.Let()
}

// due is the moment the pacer estimates it lets the wake's place out, read now
// (wakepace.Place.Estimate), and the zero time for a wake that holds no place (wake.place).
func (w *wake) due() time.Time {
	if w.place == nil {
		return time.Time{}
	}
	return w.place.Estimate()
}

// leave gives up the wake's place in the pacing, if it holds one: the turn the place would have
// taken goes to the wake behind it (wakepace.Place.Leave). A place let out already is left as it
// is.
func (w *wake) leave() {
	if w.place != nil {
		w.place.Leave()
	}
}

// WakeQueue is the queue a paced wake of kind of c waits in while its issue's run is run, and the
// one statement of the rule that sorts them (dispatch://INFRA-9073/spec#b-r-first-start-first,
// dispatch://INFRA-5682 R1, R2):
//
//   - the new queue (wakepace.New) for the claim's first start in the run (firstStart), whatever
//     mark the claim carries, which the pacer lets out before every restart and plugin refresh;
//   - the first queue (wakepace.First) for every other wake of a claim with a reason to go ahead
//     (wakeReason);
//   - the second (wakepace.Second) for every other wake, the rest of a restart's backlog, which
//     the pacer still lets out one turn in four while the first queue holds places. A displaced
//     relaunch charges no death, and neither does the relaunch of an end from outside the pod,
//     though its decision writes Claim.DeathCharged (decidedFromOutside), so each waits here.
//
// A first start is the launch of a claim that has run no process since its issue's run began: the
// root architect's start at an admission or a re-admission, a child architect's first start, and
// the first start of each phase worker's claim in the run. Every other launch is a restart: the
// resume of a claim the idle release suspended; the relaunch after a death, a displacement, an end
// from outside the pod, a daemon boot, or a controller's or operator's restart; and the launch of a
// claim that ran a process in the run and now works a later step. A first start the runtime refused
// before it started a process is still one at its next attempt, and the boot's relaunch of one it
// finds not yet launched is one too, since the claim's record of the runs it ran a process in is
// durable and moves only with a process (Claim.ProcessRun). A plugin refresh is never a first
// start, and a catch-up, which no machine parks, keeps the second queue (internal/daemon's
// catch-up lane).
//
// The gate reads it for the place it joins (placeFor, through LaunchQueue), the release of a
// launch a pause held joins it (letOutHeldLaunch), and the boot reads it for the places it takes
// (internal/daemon's placeRelaunches), so none of them sorts a claim apart. A mark that comes while
// the wake waits moves a second-queue place to the first and leaves a place in the new queue where
// it is (markMessage, markSignOff, wakepace.Place.Mark).
//
// The controller's or the operator's suspension or stop of a claim whose launch waits keeps that
// launch's position in memory (keepWakePlace): its queue, its order among the pacing's joins, and
// its original join time and turn. The claim's next launch takes the position back ahead of every
// wake that joined that queue later (placeFor, wakepace.KeptPlace.Rejoin): in the new queue where
// the position was kept there or this rule names it now, so a kept first start stays one;
// otherwise in the first queue where the position was kept there, even once the charged death that
// put it there is cleared, or where this rule names the first now, including a standing sign-off
// mark. The line its let-out writes counts its wait and turns from the original join, and a
// returned position counts in the bound the pacer keeps for a first-queue wake (wakepace.Pacer).
func WakeQueue(c *Claim, kind WakeKind, run uint64) wakepace.Queue {
	switch {
	case firstStart(c, kind, run):
		return wakepace.New
	case wakeReason(c) != "":
		return wakepace.First
	}
	return wakepace.Second
}

// firstStart is whether a wake of kind of c is the claim's first start in its issue's run run
// (WakeQueue): a launch (WakeLaunch, never WakePluginRefresh) of a claim that has run no process in
// run (ranProcessIn). Run 0 is a run no read answered — a daemon with no workflow, an issue the
// record does not hold, a read that failed — and has no first start.
func firstStart(c *Claim, kind WakeKind, run uint64) bool {
	return kind == WakeLaunch && run > 0 && !c.ranProcessIn(run)
}

// ranProcessIn is whether c ran a process in run: it records a process that is alive now
// (processAlive), which was alive when run began or started since, or it records run, or a later
// one, as a run it ran a process in (Claim.ProcessRun).
func (c *Claim) ranProcessIn(run uint64) bool {
	return c.processAlive() || c.ProcessRun >= run
}

// processAlive is whether c records a process whose end it does not record (Claim.ProcessEnded):
// the daemon knows that process alive.
func (c *Claim) processAlive() bool {
	return c.Locator != nil && c.ProcessEndedAt().IsZero()
}

// LaunchQueue is the queue a paced wake of kind of c waits in now (WakeQueue), with the run of c's
// issue read through deps (Deps.IssueRun). A wake that is no first start whatever the run — a kind
// other than WakeLaunch, or a claim whose process is alive — reads nothing, and neither does a
// daemon that reads no run. A read that fails logs a Warn line naming the claim and the error, and
// the wake is classed as one of no run, so it waits as a restart rather than not at all. The gate
// reads it (placeFor), and so does the boot's placement (internal/daemon's placeRelaunches), which
// is why it is exported: both take one class.
func LaunchQueue(ctx context.Context, deps *Deps, c *Claim, kind WakeKind) wakepace.Queue {
	if deps.IssueRun == nil || kind != WakeLaunch || c.processAlive() {
		return WakeQueue(c, kind, 0)
	}
	run, err := deps.IssueRun(ctx, *c)
	if err != nil {
		log := deps.Log
		if log == nil {
			log = slog.Default()
		}
		log.Warn("supervise: could not read the run of the claim's issue; its launch waits as a restart",
			"claim", string(c.Token), "error", err)
		run = 0
	}
	return WakeQueue(c, kind, run)
}

// WakeReason is why a paced wake of a claim goes ahead in the pacing's first queue (wakeReason),
// which the line of a wake the first queue lets out names (WakeRanFields); the empty WakeReason is
// none.
type WakeReason string

const (
	// WakeReasonSignOff is the merger's start after the owner's sign-off (Claim.SignOffMarked),
	// which the sign-off means to start at once.
	WakeReasonSignOff WakeReason = "sign-off"
	// WakeReasonMessage is a wake for a role with an Envoy message waiting (Claim.MessageMarked),
	// which Envoy drops once it has kept it an hour.
	WakeReasonMessage WakeReason = "message"
	// WakeReasonDeath is the relaunch of a role whose own process died (Claim.chargedDeath).
	WakeReasonDeath WakeReason = "death"
)

// wakeReason is the reason a paced wake of c goes ahead (WakeReason), and "" for none. Where two
// hold it names the first in the order below.
func wakeReason(c *Claim) WakeReason {
	switch {
	case c.SignOffMarked():
		return WakeReasonSignOff
	case c.MessageMarked():
		return WakeReasonMessage
	case c.chargedDeath():
		return WakeReasonDeath
	}
	return ""
}

// KeepCarriedPlace is whether a paced launch of class queue (LaunchQueue) keeps carried, a place
// its caller took for it earlier that still waits, and the one statement of how the class moves
// such a place. A first start's launch (queue wakepace.New) keeps no place that waits outside the
// new queue: the place is given up (wakepace.Place.Leave), the turn it would have taken going to
// the wake behind it, and the launch takes a place in the new queue instead. Every other carried
// place is kept: one that waits in the second queue while the claim's current reason names the
// first moves there (wakepace.Place.Mark), as a mark moves a waiting wake (markMessage,
// markSignOff), and one in the new queue stays there whatever the class. A place the pacer let out
// since its caller last read it, as the class was read, is kept too: its turn has come, and the
// launch runs on it. The gate keeps the place
// a launch carries by it (placeFor), and the boot the place a sweep before took for a launch it
// places again (internal/daemon's placeRelaunches), which is why it is exported: both move a kept
// place by one rule.
func KeepCarriedPlace(carried *wakepace.Place, queue wakepace.Queue) bool {
	if _, out := carried.Let(); out {
		return true
	}
	if queue == wakepace.New && carried.Queue() != wakepace.New {
		carried.Leave()
		return false
	}
	if queue == wakepace.First {
		carried.Mark()
	}
	return true
}

// placeFor is the place a paced launch of this claim, a wake of kind, waits in: carried, the place
// its caller took for it (RequestSpawn.Place, RecordedDeath.Place), by the rule RequestSpawn.Place
// states; else, where a suspension or stop kept an unspent position for the claim's launch
// (Machine.keptPlace), that position taken back (wakepace.KeptPlace.Rejoin) in the greater of the
// queue it was kept in and the class the claim reads now (LaunchQueue): in the new queue where it
// was kept there or the launch is a first start, in the first queue where it was kept there or the
// claim's current reason names the first, and in the second otherwise. A position spent before
// Rejoin joins afresh, as does a launch with no position.
//
// The class is read only where it decides something. A carried place the pacer let out less than
// an interval before now runs at once, and one that waits in the new queue stays there, whatever
// the class. Any other carried place that still waits is kept or given up by the class
// (KeepCarriedPlace), and one given up has the launch join the new queue afresh, with a line that
// says so: the boot classes each launch by the same rule (internal/daemon's placeRelaunches), so
// only a class that moved since its pass, or a read of the run that failed there, gives one up. A
// carried place the pacer let out an interval or more before now is not run at once: the launch
// joins its queue afresh, and the gate says so.
func (m *Machine) placeFor(ctx context.Context, carried *wakepace.Place, now time.Time, kind WakeKind) *wakepace.Place {
	if carried == nil {
		queue := LaunchQueue(ctx, &m.deps, &m.claim, kind)
		if kept := m.keptPlace; !kept.IsZero() {
			return kept.Rejoin(queue)
		}
		return m.deps.WakePace.Pacer.Join(queue)
	}
	let, out := carried.Let()
	switch {
	case out && now.Sub(let.At) < m.deps.WakePace.Interval:
		return carried
	case !out && carried.Queue() == wakepace.New:
		return carried
	}
	queue := LaunchQueue(ctx, &m.deps, &m.claim, kind)
	if !out {
		if KeepCarriedPlace(carried, queue) {
			return carried
		}
		place := m.deps.WakePace.Pacer.Join(queue)
		m.log.Info("supervise: the place this first start's caller took waits outside the new queue; it is given up, and the launch joins the new queue",
			"carriedQueue", carried.Queue().String(), "queue", queue.String(), "due", place.Estimate())
		return place
	}
	place := m.deps.WakePace.Pacer.Join(queue)
	m.log.Warn("supervise: this launch reached the wake gate an interval or more after the pacing let out the place its caller took; it joins its queue afresh",
		"letOut", let.At, "late", now.Sub(let.At), "queue", queue.String(), "due", place.Estimate())
	return place
}

// bindWake hands place the release that fires this machine's TimerWake when the pacer lets the
// place out, through the pipeline every other timer of the machine takes: the Timer event is taken
// first, under the next sequence number (nextTimer), and recorded as TimerWake with the place
// itself as its cancel (placeTimer), so that whatever disarms the timer gives the place up, and a
// release that comes after the timer was replaced or dropped is ignored as a stale timer is
// (Machine.fence). A place the pacer has let out already reports its Let and true, and nothing is
// recorded: the caller runs the wake itself (reserveWake, letOutHeldLaunch), or arms TimerWake at
// the let-out moment so the wake runs at once through its own timer (rebindWake).
func (m *Machine) bindWake(place *wakepace.Place) (wakepace.Let, bool) {
	ev := m.nextTimer(TimerWake, "")
	if let, out := place.Bind(func(wakepace.Let) { m.fire(ev) }); out {
		return let, true
	}
	m.timers[TimerWake] = armed{seq: ev.Seq, cancel: placeTimer{place}}
	return wakepace.Let{}, false
}

// rebindWake binds TimerWake to place for a wake taken up at a place it did not join in this
// decision (reparkWake, takeEarlierPlace). A place that still waits fires the timer at its let-out
// (bindWake). One the pacer has let out meanwhile arms the timer at that let-out's moment, which
// has come, so the wake runs at once through its own timer, as its let-out would have run it.
func (m *Machine) rebindWake(place *wakepace.Place) {
	if let, out := m.bindWake(place); out {
		m.armAt(TimerWake, let.At, "")
	}
}

// placeTimer is TimerWake's cancel while its wake waits in the pacing's queue (bindWake): the
// release the place holds is the timer, so stopping it gives the place up (wakepace.Place.Leave),
// and the turn the place would have taken goes to the wake behind it, since a waiting place has
// drawn nothing of the limiter. A place the pacer has let out already is left as it is, and Stop
// reports false, as a timer's Stop does once it has fired.
type placeTimer struct{ place *wakepace.Place }

func (t placeTimer) Stop() bool {
	t.place.Leave()
	_, out := t.place.Let()
	return !out
}

// detachWake takes TimerWake off the wake it holds without giving up that wake's place
// (dropWakeFor): a place's release is replaced by none (wakepace.Place.Bind), so the place waits
// on in its queue and a let-out finds nothing to fire, and the timer is forgotten rather than
// stopped, since stopping it would leave the place (placeTimer). A release already on its way is
// a Timer this machine no longer records, and is ignored as a stale timer is (Machine.fence).
// Any other TimerWake — the clock's, armed at the let-out of a place taken up again
// (reparkWake) — is disarmed as any timer is.
func (m *Machine) detachWake() {
	if a, ok := m.timers[TimerWake]; ok {
		if waiting, binds := a.cancel.(placeTimer); binds {
			waiting.place.Bind(nil)
			delete(m.timers, TimerWake)
			return
		}
	}
	m.disarm(TimerWake)
}

// takeEarlierPlace is whether the wake the pacing holds over this claim moves to carried, a place
// the boot took earlier in the pacing's order for the same launch (RecordedDeath.Place), and it
// moves the wake there when it does. The boot's replay of a recorded death and the runtime's first
// report of that death raise one relaunch, and a report that reaches the machine after the boot's
// pass placed that relaunch, and before the replay, parks it at a place of its own behind every
// place the pass took in its queue; moved, the relaunch waits at the place the boot gave it, and
// its own is given up (placeTimer), the turn it would have taken going to the wake behind it.
//
// The wake moves to a carried place the pacer would let out before its own (wakepace.Place.Before)
// and to one the pacer let out less than an interval ago, which runs the wake at once, through its
// timer. A carried place let out an interval or more ago is not taken, for the reason the gate
// joins such a place afresh (placeFor): run now, a place that late would let out at once every
// launch the pass placed with it. A carried place the wake does not take is given up as the
// decision ends (Machine.handle). Only a wake of the pacing's own moves: a launch the pause's gate
// holds or one waiting for its pod's start has no place of the pacing's to move.
//
// The wake runs from carried, so it takes the due time carried's join was given
// (wakepace.Place.Joined): the line its run writes names that due time beside what moved carried
// while it waited (wakeRan), all of one join.
//
// Nothing is told the daemon here: the wake still waits in a queue, which it was told at the end
// of the decision that parked it (tellWakeQueue), and its let-out is told when it comes (wakeNow).
func (m *Machine) takeEarlierPlace(carried *wakepace.Place) bool {
	w := m.pacedWake()
	if carried == nil || w == nil || w.place == nil || !m.placeBefore(carried, w.place) {
		return false
	}
	m.log.Info("supervise: the relaunch a report of the recorded death parked takes the place the boot took for it",
		"due", carried.Estimate(), "queue", carried.Queue().String())
	w.place, w.dueAtJoin = carried, carried.Joined().Due
	m.rebindWake(carried)
	return true
}

// placeBefore is whether the pacer lets carried out before own, a place that still waits: carried
// waits ahead of own under the turn rule (wakepace.Place.Before), or the pacer let carried out
// less than an interval ago (takeEarlierPlace).
func (m *Machine) placeBefore(carried, own *wakepace.Place) bool {
	let, out := carried.Let()
	if !out {
		return carried.Before(own)
	}
	_, ownOut := own.Let()
	return !ownOut && m.deps.Clock.Now().Sub(let.At) < m.deps.WakePace.Interval
}

// carriedPlace is the place in the wake pacing ev carries for the launch it raises, the one the
// boot took (RequestSpawn.Place, RecordedDeath.Place), and nil for none.
func carriedPlace(ev Event) *wakepace.Place {
	switch ev := ev.(type) {
	case RequestSpawn:
		return ev.Place
	case RecordedDeath:
		return ev.Place
	}
	return nil
}

// leaveUntaken gives carried up at the end of the decision of the event that carried it, unless
// the wake the machine holds now waits at it (Machine.handle): a refusal, an ignore, a launch the
// lifecycle refuses or the pause's gate holds, a launch that joined afresh, and a replay that
// moved no wake each leave it untaken, and the turn it would have taken goes to the wake behind
// it. A place the pacer has let out already is left as it is.
func (m *Machine) leaveUntaken(carried *wakepace.Place) {
	if m.wake == nil || m.wake.place != carried {
		carried.Leave()
	}
}

// messageMarked is the MessageMarked row: the claim is marked for the message the listener's
// report carried (markMessage), and nothing else of it changes.
func messageMarked(m *Machine, _ context.Context, ev Event) error {
	m.markMessage(ev.(MessageMarked).At)
	return nil
}

// markMessage marks the claim for an Envoy message waiting since at (Claim.MessageMarkAt): the
// mark becomes at where none stands, and of two standing marks the earlier is kept, since it is
// the message that has waited longest, and the first Envoy drops. A wake of the claim that waits
// in the pacing's second queue moves to the first (wakepace.Place.Mark), its turns still counted
// from its join, and a first start's wake in the new queue stays where it is, which goes before
// the first queue already, so the class every paced wake of the claim waits in stays the one
// WakeQueue names. It writes nothing to the store, as MessageMarked states.
func (m *Machine) markMessage(at time.Time) {
	c := &m.claim
	if !c.MessageMarked() || at.Before(c.MessageMarkAt) && at.After(c.LastTurnStart) {
		c.MessageMarkAt = at
	}
	if c.MessageMarked() {
		m.moveWakeToFirst("supervise: a waiting Envoy message marks this claim; its paced wake moves to the message queue",
			c.MessageMarkAt)
	}
}

// signOffMarked is the SignOffMarked row (markSignOff).
func signOffMarked(m *Machine, _ context.Context, ev Event) error {
	m.markSignOff(ev.(SignOffMarked))
	return nil
}

// markSignOff takes the mark the store holds for the merger's start that start row marked.Row,
// made at marked.At, carries after the owner's sign-off of the merger's entry marked.Entry
// (Claim.SignOffMarkRow), the zero time for a mark the store holds ended. A newer row's mark
// replaces the claim's, and an ended mark of the claim's own row ends the claim's copy; nothing
// marks a row the claim holds already, so a retry of a row whose mark ended never revives it, as
// the store never marks such a row again (store.MarkClaimSignOff). A wake of the claim that waits
// in the pacing's second queue, a launch a start raised before the mark came, moves to the first;
// a first start's wake in the new queue stays where it is (moveWakeToFirst).
func (m *Machine) markSignOff(marked SignOffMarked) {
	c := &m.claim
	switch {
	case marked.Row > c.SignOffMarkRow:
		c.SignOffMarkRow, c.SignOffMarkAt, c.SignOffMarkEntry = marked.Row, marked.At, marked.Entry
	case marked.Row == c.SignOffMarkRow && marked.At.IsZero():
		c.endSignOffMark()
	}
	if c.SignOffMarked() {
		m.moveWakeToFirst("supervise: the merger's start after the owner's sign-off marks this claim; its paced wake moves to the first queue",
			c.SignOffMarkAt)
	}
}

// moveWakeToFirst is the move a mark that stands makes of the claim's waiting wake (markMessage,
// markSignOff): a wake whose place waits in the pacing's second queue moves to the back of the
// first, its turns still counted from its join (wakepace.Place.Mark), and writes line with the
// mark that moved it. A place in the first queue, or in the new queue, which holds a first start
// whatever its mark and goes before the first, is left where it is, and nothing is written.
//
// The line names the due time the wake held before the move and the one it holds after it, since
// a move to the back of a long first queue can put a wake later than it stood.
func (m *Machine) moveWakeToFirst(line string, markedAt time.Time) {
	w := m.wake
	if w == nil || w.place == nil {
		return
	}
	was := w.place.Estimate()
	if !w.place.Mark() {
		return
	}
	m.log.Info(line, "kind", w.kind, "markedAt", markedAt, "wasDue", was, "due", w.place.Estimate())
}

// keepWakePlace keeps a waiting launch's position before letGo disarms its timer, for the claim's
// next launch (Machine.keptPlace, placeFor), at a controller's or operator's suspension or stop
// (keepsWakePlace). Only a wake that starts a process holds one (StartsProcess). Keep and a racing
// turn are decided under the pacer's lock: a returned place let out first has spent its position,
// and Keep answers nothing (wakepace.Place.Keep).
func (m *Machine) keepWakePlace() {
	w := m.wake
	if w == nil || w.place == nil || !StartsProcess(w.kind) {
		return
	}
	if kept, waiting := w.place.Keep(); waiting {
		m.keptPlace = kept
	}
}
