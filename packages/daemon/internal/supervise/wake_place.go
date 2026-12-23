package supervise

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

func (w *wake) letOut() (wakepace.Let, bool) {
	if w.place == nil {
		return wakepace.Let{}, false
	}
	return w.place.Let()
}

func (w *wake) due() time.Time {
	if w.place == nil {
		return time.Time{}
	}
	return w.place.Estimate()
}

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
// A controller's or operator's suspension or stop keeps a waiting launch's position
// (keepWakePlace). The claim's next launch takes it back ahead of later joins, including after a
// daemon restart. The let-out counts its wait from the original join and its turns within the
// current boot (wakepace.Pacer).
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

func (m *Machine) placeFor(carried *wakepace.Place, now time.Time) *wakepace.Place {
	queue := WakeQueue(&m.claim)
	if carried == nil {
		if kept := m.keptPlace; !kept.IsZero() {
			return kept.Rejoin(queue)
		}
		return m.deps.WakePace.Pacer.Join(queue)
	}
	if returned, ok := m.keptPlace.ReplaceLaterBootPlace(carried, queue); ok {
		return returned
	}
	let, out := carried.Let()
	if !out {
		if queue == wakepace.First {
			carried.Mark()
		}
		return carried
	}
	if now.Sub(let.At) < m.deps.WakePace.Interval {
		return carried
	}
	place := m.deps.WakePace.Pacer.Join(queue)
	m.log.Warn("supervise: this launch reached the wake gate an interval or more after the pacing let out the place its caller took; it joins its queue afresh",
		"letOut", let.At, "late", now.Sub(let.At), "queue", queue.String(), "due", place.Estimate())
	return place
}

func (m *Machine) bindWake(place *wakepace.Place) (wakepace.Let, bool) {
	ev := m.nextTimer(TimerWake, "")
	if let, out := place.Bind(func(wakepace.Let) { m.fire(ev) }); out {
		return let, true
	}
	m.timers[TimerWake] = armed{seq: ev.Seq, cancel: placeTimer{place}}
	return wakepace.Let{}, false
}

func (m *Machine) rebindWake(place *wakepace.Place) {
	if let, out := m.bindWake(place); out {
		m.armAt(TimerWake, let.At, "")
	}
}

type placeTimer struct{ place *wakepace.Place }

func (t placeTimer) Stop() bool {
	t.place.Leave()
	_, out := t.place.Let()
	return !out
}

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

func (m *Machine) placeBefore(carried, own *wakepace.Place) bool {
	let, out := carried.Let()
	if !out {
		return carried.Before(own)
	}
	_, ownOut := own.Let()
	return !ownOut && m.deps.Clock.Now().Sub(let.At) < m.deps.WakePace.Interval
}

func carriedPlace(ev Event) *wakepace.Place {
	switch ev := ev.(type) {
	case RequestSpawn:
		return ev.Place
	case RecordedDeath:
		return ev.Place
	}
	return nil
}

func (m *Machine) leaveUntaken(carried *wakepace.Place) {
	if m.wake == nil || m.wake.place != carried {
		carried.Leave()
	}
}

func messageMarked(m *Machine, ctx context.Context, ev Event) error {
	return m.markMessage(ctx, ev.(MessageMarked))
}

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

func signOffMarked(m *Machine, _ context.Context, ev Event) error {
	m.markSignOff(ev.(SignOffMarked))
	return nil
}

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

func (m *Machine) keepWakePlace() {
	w := m.wake
	if w == nil || w.place == nil || !StartsProcess(w.kind) {
		return
	}
	if kept, waiting := w.place.Keep(); waiting {
		m.keptPlace = kept
	}
}
