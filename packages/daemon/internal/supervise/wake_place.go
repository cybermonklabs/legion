package supervise

// A wake's place in the pacing's queues: the queue a paced wake of a claim waits in and the reason
// it goes ahead there (WakeQueue, wakeReason), the place it takes there at the rank of its issue
// and the bound it waits there by (placeFor, issueRank, boundPlace), the moves a
// message mark, a sign-off mark and a place the boot took earlier make it (markMessage,
// markSignOff, takeEarlierPlace), the position a suspension or stop keeps for the claim's next
// launch (keepWakePlace), and the binding of the machine's TimerWake to that place (bindWake,
// placeTimer). Whether a launch waits for its place, runs at once or is held by the pause is the
// wake gate's decision, in wake.go (reserveWake, wakeNow).

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// NewPacer is the wake pacer a daemon builds over limiter on clock, the clock its machines keep
// (internal/daemon's run): the pacer reads that clock's now and arms its turns on it (Clock.At),
// so a paced wake comes due on the clock that times everything else of a machine.
func NewPacer(limiter *wakepace.Limiter, clock Clock) *wakepace.Pacer {
	return wakepace.NewPacer(limiter, clock.Now, func(at time.Time, f func()) { clock.At(at, f) })
}

// startOwedBound is the most a start the claim is owed waits in the wake pacing, counted from when
// it was first owed (Claim.OwedStartSince): past it the wake leaves its queue, outside the rate, and
// runs (boundPlace), and the daemon says so at Warn (startOverdueLine). The pacing spreads a wave of
// session loads so that they do not all land at once, which is no reason to leave the work of an
// open step waiting on a stopped agent without end: the bound is where spreading the wave gives way
// to that work.
const startOwedBound = 10 * time.Minute

// startOverdueLine is the line of a start that waited past startOwedBound, at Warn, naming the
// claim, its issue and how long the start waited (tellOverdue).
const startOverdueLine = "supervise: an owed start waited past its bound in the wake pacing; it runs now, outside the rate"

// tellOverdue writes startOverdueLine for a wake the pacing let out at its bound
// (wakepace.Let.Overdue).
func (m *Machine) tellOverdue(let wakepace.Let) {
	if !let.Overdue {
		return
	}
	owed := m.claim.OwedStartSince()
	m.log.Warn(startOverdueLine, "issue", m.claim.Issue, "owedSince", owed, "waited", let.At.Sub(owed))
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

// WakeQueue is the queue a paced wake of c waits in, and the one statement of the rule that sorts
// them (dispatch://INFRA-5682 R1, R2): the first queue (wakepace.First) for a claim with a reason
// to go ahead (wakeReason), and the second (wakepace.Second) for every other. A displaced relaunch
// charges no death, and neither does the relaunch of an end from outside the pod, though its
// decision writes Claim.DeathCharged (decidedFromOutside), so each waits in the second queue with
// the rest of a restart's backlog, which the pacer still lets out one turn in four. The gate reads
// it for the place it joins (placeFor), a mark that comes while the wake waits moves the wake by
// it (markMessage, markSignOff), the release of a launch a pause held joins it (letOutHeldLaunch),
// and the boot reads it for the places it takes (internal/daemon's placeRelaunches), so none of
// them sorts a claim apart.
//
// The controller's or the operator's suspension or stop of a claim whose launch waits keeps that
// launch's position in memory (keepWakePlace): its queue, its order among the pacing's joins, and
// its original join time and turn. The claim's next launch takes the position back ahead of every
// wake that joined that queue later (placeFor), in the first queue where the position was kept
// there, even once the charged death that put it there is cleared, or where this rule names the
// first now, including a standing sign-off mark. The line its let-out writes counts its wait and
// turns from the original join, and a returned position counts in the bound the pacer keeps for a
// first-queue wake (wakepace.Pacer).
func WakeQueue(c *Claim) wakepace.Queue {
	if wakeReason(c) != "" {
		return wakepace.First
	}
	return wakepace.Second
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

// placeFor is the place a paced launch of this claim waits in: carried, the place its caller took
// for it (RequestSpawn.Place, RecordedDeath.Place), by the rule RequestSpawn.Place states; else,
// where a suspension or stop kept an unspent position for the claim's launch (Machine.keptPlace),
// that position taken back (wakepace.KeptPlace.Rejoin), in the first queue where it was kept there
// or where the claim's current reason names the first, and in the second otherwise. A position
// spent before Rejoin joins afresh, as does a launch with no position, each at the rank of the
// claim's issue (issueRank). A carried place that waits in the second queue while the claim's
// current reason names the first moves there (wakepace.Place.Mark), as a mark moves a waiting wake
// (markMessage, markSignOff). A carried place the pacer let out an interval or more before now is
// not run at once: the launch joins its queue afresh, and the gate says so. Whichever place it is,
// it is bounded by the start the claim is owed (boundPlace).
func (m *Machine) placeFor(ctx context.Context, carried *wakepace.Place, now time.Time) *wakepace.Place {
	queue := WakeQueue(&m.claim)
	place := carried
	if carried == nil {
		if kept := m.keptPlace; !kept.IsZero() {
			place = kept.Rejoin(queue)
		} else {
			place = m.deps.WakePace.Pacer.Join(queue, m.issueRank(ctx))
		}
	} else if let, out := carried.Let(); !out {
		if queue == wakepace.First {
			carried.Mark()
		}
	} else if now.Sub(let.At) >= m.deps.WakePace.Interval {
		place = m.deps.WakePace.Pacer.Join(queue, m.issueRank(ctx))
		m.log.Warn("supervise: this launch reached the wake gate an interval or more after the pacing let out the place its caller took; it joins its queue afresh",
			"letOut", let.At, "late", now.Sub(let.At), "queue", queue.String(), "due", place.Estimate())
	}
	m.boundPlace(place)
	return place
}

// issueRank is the rank admission reads of the claim's issue (Deps.IssueRank), read under the RPC
// timeout. A read that fails is logged and answers the zero Rank: the place waits after every
// ranked place rather than not at all.
func (m *Machine) issueRank(ctx context.Context) wakepace.Rank {
	if m.deps.IssueRank == nil {
		return wakepace.Rank{}
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	rank, err := m.deps.IssueRank(reading, m.claim.Issue)
	if err != nil {
		m.log.Warn("supervise: could not read the rank of the claim's issue; its launch waits after every ranked one", "error", err)
		return wakepace.Rank{}
	}
	return rank
}

// boundPlace lets place out startOwedBound after the start the claim is owed was raised
// (Claim.OwedStartSince), outside the rate, if it still waits then (wakepace.Place.LetOutBy). A
// bound that has come lets the place out at once, so it is set before the place is bound to
// TimerWake (bindWake), whose release takes the machine's lock.
func (m *Machine) boundPlace(place *wakepace.Place) {
	if owed := m.claim.OwedStartSince(); !owed.IsZero() {
		place.LetOutBy(owed.Add(startOwedBound))
	}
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
	m.boundPlace(carried)
	m.rebindWake(carried)
	return true
}

// placeBefore is whether the pacer lets carried out before own, a place that still waits: carried
// waits ahead of own under the share rule (wakepace.Place.Before), or the pacer let carried out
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

// messageMarked is the MessageMarked row: the claim takes the mark the store holds (markMessage),
// and nothing else of it changes.
func messageMarked(m *Machine, ctx context.Context, ev Event) error {
	return m.markMessage(ctx, ev.(MessageMarked))
}

// markMessage takes the claim's message mark from the store (Claim.MessageMarkAt), where
// store.MarkClaimMessageTx keeps the earlier of two standing marks, since it is the message that
// has waited longest, and the first Envoy drops, and the claim's retirement clears it (the store's
// PutClaim). A wake of the claim that waits in the pacing's second queue moves to the first once
// the mark stands (wakepace.Place.Mark), its turns still counted from its join, so the class every
// paced wake of the claim waits in stays the one WakeQueue names. It writes nothing to the store,
// as MessageMarked states.
//
// It reads the mark rather than taking marked.At, the mark the daemon's write answered: the event
// reaches the machine after that write has committed, and can wait behind a write that has ended
// the mark since, the claim's retirement and the start that then brings the claim back. A mark
// taken from the event then would stand in memory alone and put the token's next run's first wake
// in the message queue, late for a message Envoy dropped long before. A retired claim reads none
// and takes none, as the store's mark takes none for it: the store's write of the retirement may
// still be owed (repair), and the row then still holds the mark the retirement ended.
//
// A read that fails takes marked.At by the store's rule instead, and the decision goes on: the
// event is the claim's one word of the mark, so a wake already waiting in the second queue would
// otherwise wait there past the hour Envoy keeps the message. The event's mark has ended only
// where the claim retired and a start brought it back since the mark was made, and then it costs
// the next run's first wake a turn ahead in the first queue, not a message.
func (m *Machine) markMessage(ctx context.Context, marked MessageMarked) error {
	c := &m.claim
	if c.State == StateRetired {
		return nil
	}
	reading, cancel := m.bounded(ctx)
	stored, found, err := m.deps.Store.ReadClaim(reading, c.Token)
	cancel()
	switch {
	case err != nil:
		m.log.Warn("supervise: the claim's message mark could not be read; the claim takes the mark the daemon posted",
			"posted", marked.At, "error", err)
		if !c.MessageMarked() || marked.At.Before(c.MessageMarkAt) && marked.At.After(c.LastTurnStart) {
			c.MessageMarkAt = marked.At
		}
	case !found:
		return nil
	default:
		if !stored.MessageMarkAt.Equal(marked.At) {
			m.log.Info("supervise: the store holds another message mark than the one the daemon posted; the claim takes the store's",
				"posted", marked.At, "stored", stored.MessageMarkAt)
		}
		c.MessageMarkAt = stored.MessageMarkAt
	}
	if c.MessageMarked() {
		m.moveWakeToFirst("supervise: a waiting Envoy message marks this claim; its paced wake moves to the message queue",
			c.MessageMarkAt)
	}
	return nil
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
// in the pacing's second queue, a launch a start raised before the mark came, moves to the first.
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
// mark that moved it.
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
