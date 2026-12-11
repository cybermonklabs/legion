package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below are the machine rows of the identity table (docs/architecture.md, "Moves"), each
// on an outcome rig whose relay starts a session's relay where the row says. Each reads the move
// counts from the rig's /metrics registry. A move is counted once, by the relay's first consumer
// start, never by a delivery the broker may repeat.

// moveSeries is envoy_session_relay_moves_total of kind, as /metrics renders it.
func moveSeries(kind string) string {
	return relayMovesMetric + `{kind="` + kind + `"}`
}

// elsewhereMachine is the machine id the rows' previous entries name: another machine than the
// rig's own (newListenerDeliveryHarnessOn's test-machine).
const elsewhereMachine = "elsewhere-machine"

// registeredElsewhere writes sessionID's entry as another machine's registration in consumer
// delivery at epoch-0, and waits for the rig's copy of the session cache to read it: a
// registration through the rig then reads that entry as the session's previous one.
func registeredElsewhere(t *testing.T, rig *outcomeRig, sessionID string) {
	t.Helper()
	if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: elsewhereMachine, Delivery: session.DeliveryConsumer, Epoch: "epoch-0", Projects: []string{}}); err != nil {
		t.Fatalf("register %s through %s: %v", sessionID, elsewhereMachine, err)
	}
	testwait.Until(t, "the session cache to read "+sessionID+" as "+elsewhereMachine+"'s", func() (string, bool) {
		entry, err := rig.harness.sessions.Get(sessionID)
		return entry.MachineID, err == nil && entry.MachineID == elsewhereMachine
	})
}

// moveMarkOf is rig's relays' machine mark of sessionID (relayMoveMarks), and whether they hold one.
func moveMarkOf(rig *outcomeRig, sessionID string) (relayMoveMark, bool) {
	rig.relays.moves.mu.Lock()
	defer rig.relays.moves.mu.Unlock()
	mark, marked := rig.relays.moves.marks[sessionID]
	return mark, marked
}

// moveMarked reports whether rig's relays hold a machine mark of sessionID (relayMoveMarks).
func moveMarked(rig *outcomeRig, sessionID string) bool {
	_, marked := moveMarkOf(rig, sessionID)
	return marked
}

// moveOf is the move judgment of sessionID's relay, the relay the finisher has not ended.
func moveOf(t *testing.T, rig *outcomeRig, sessionID string) relayMoveJudgment {
	t.Helper()
	rig.relays.framesMu.Lock()
	defer rig.relays.framesMu.Unlock()
	for record := range rig.relays.records {
		if record.sessionID == sessionID && !record.ending {
			return record.move
		}
	}
	t.Fatalf("no relay of %s is live", sessionID)
	return relayMoveJudgment{}
}

// relayHeldAtRegistered is a session relay whose registered runs before first, once: the handler
// tells the relay of a registration only after first returned.
type relayHeldAtRegistered struct {
	sessionRelay
	first func(sessionID string)
	done  bool
}

func (r *relayHeldAtRegistered) registered(sessionID string, epochChanged bool, heard uint64, floor relayConsumerFloor) {
	if !r.done {
		r.done = true
		r.first(sessionID)
	}
	r.sessionRelay.registered(sessionID, epochChanged, heard, floor)
}

// A registration whose previous entry names consumer delivery on another machine id sets the
// session's machine mark before its entry write, and the run the cache's watch starts from that
// write takes it at its relay's first consumer start, before the handler tells the relay of the
// registration: the move counts once, of kind machine, while the handler is held there. A later
// registration of a new epoch, whose previous entry the rig's cache reads as another machine's
// again while the loop is held, sets a mark too, but the run it starts is a new run of the same
// relay, which judges no move again: the count stays at one.
func TestAMoveMarkSetBeforeTheEntryWriteReachesARunTheWatchStarted(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	gate := newLoopGate(t, rig.relays)
	rig.relays.setOwned(true)
	const sessionID = "ses_move_machine"
	startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	registeredElsewhere(t, rig, sessionID)
	var first relayView
	held := &relayHeldAtRegistered{sessionRelay: rig.relays, first: func(string) {
		first = rig.awaitStarted(t, sessionID)
		awaitCounts(t, rig.met, outcomeCounts{moveSeries(moveMachine): 1, moveSeries(moveBinding): 0})
		if move := moveOf(t, rig, sessionID); move.kind != moveMachine || move.bind != nil {
			t.Fatalf("the relay the watch started judged %+v, want a machine move with no bind's evidence", move)
		}
	}}
	rig.deps.consumers.relay = held
	rig.register(t, sessionID)
	if !held.done {
		t.Fatal("the registration never told the relay of itself")
	}
	rig.deps.consumers.relay = rig.relays
	requireCounts(t, rig.met, outcomeCounts{moveSeries(moveMachine): 1, moveSeries(moveBinding): 0})
	if moveMarked(rig, sessionID) {
		t.Fatalf("the mark of %s stands after the relay's first start took it", sessionID)
	}

	gate.holdLoop(t, rig.relays)
	registeredElsewhere(t, rig, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	if !moveMarked(rig, sessionID) {
		t.Fatalf("the registration of %s whose previous entry named %s set no mark", sessionID, elsewhereMachine)
	}
	gate.release()
	owner := testwait.Until(t, "a new run of the relay of "+sessionID+" to start its consumer", func() (relayView, bool) {
		view, ok := rig.relayOf(sessionID)
		return view, ok && view.owner != first.owner && rig.ownerOf(t, sessionID).restartedAt.Load() != 0
	})
	if owner.id != first.id {
		t.Fatalf("the registration of a new epoch started relay %s, want a new run of relay %s", owner.id, first.id)
	}
	requireCounts(t, rig.met, outcomeCounts{moveSeries(moveMachine): 1, moveSeries(moveBinding): 0})
}

// A registration whose previous entry names consumer delivery on another machine id sets a pending
// machine mark before its entry write, and an answer other than 200 clears that mark of its own.
//
// Where the write did not land - the bucket refused it, and the registration answered the 503 of a
// session registry it could not write - no mark stands after the answer.
//
// Where the write landed and the answer was refused after it - the 503 of a registration whose own
// known-session record another write beat - this listener's session cache applied that write, a
// change from the other machine's entry to this one's, which set a mark of its own, stamped at once
// with the relay set's bind epoch, still its first, 0; it replaced the registration's pending mark,
// so the refusal leaves it standing (relayMoveMarks). The entry the write left moved the session
// here, and the relay that the binding's gain starts for it afterwards, under a bind that read no
// other holder, takes that mark and counts one machine move.
func TestARefusedRegistrationClearsItsOwnMoveMark(t *testing.T) {
	t.Parallel()
	t.Run("a write that did not land", func(t *testing.T) {
		t.Parallel()
		rig := newOutcomeRig(t)
		const sessionID = "ses_move_refused_unlanded"
		registeredElsewhere(t, rig, sessionID)
		// A stopped watcher's handle is the one swapSessionBucket swaps (its own comment).
		rig.harness.sessions.StopWatch()
		var beforeWrite relayMoveMark
		markedBeforeWrite := false
		swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv nats.KeyValue) nats.KeyValue {
			return refusingEntryKV{KeyValue: kv, before: func() { beforeWrite, markedBeforeWrite = moveMarkOf(rig, sessionID) }}
		})
		refusal := rig.refusedSubscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if refusal.status != http.StatusServiceUnavailable || !strings.Contains(refusal.Error, "session registry unavailable") {
			t.Fatalf("the registration answered %d %s, want the 503 of a session entry that could not be written", refusal.status, refusal.raw)
		}
		if !markedBeforeWrite || beforeWrite.stamped {
			t.Fatalf("before its entry write the registration of %s whose previous entry named %s held mark %+v (%t), want a pending mark", sessionID, elsewhereMachine, beforeWrite, markedBeforeWrite)
		}
		if mark, marked := moveMarkOf(rig, sessionID); marked {
			t.Fatalf("the refused registration whose write did not land left the mark %+v of %s", mark, sessionID)
		}
	})
	t.Run("a write that landed", func(t *testing.T) {
		t.Parallel()
		rig := newKnownGapRig(t)
		const sessionID = "ses_move_refused"
		startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
		registeredElsewhere(t, rig, sessionID)
		knownRecordWrittenUnder(t, rig, sessionID)
		markedBeforeAnswer := false
		rig.deps.consumers.beforeAnswer = func() { markedBeforeAnswer = moveMarked(rig, sessionID) }
		requireKnownRecordRefusal(t, rig.refusedSubscribe(t, consumerRegistration(sessionID, "epoch-1")))
		rig.deps.consumers.beforeAnswer = nil
		if !markedBeforeAnswer {
			t.Fatalf("the registration of %s whose previous entry named %s set no mark before its answer", sessionID, elsewhereMachine)
		}
		if mark, marked := moveMarkOf(rig, sessionID); !marked || !mark.stamped || mark.epoch != 0 {
			t.Fatalf("after the refusal the mark of %s is %+v (%t), want the landed write's cache mark, stamped with the first bind epoch, 0", sessionID, mark, marked)
		}
		rig.relays.setOwned(true)
		rig.awaitStarted(t, sessionID)
		requireCounts(t, rig.met, outcomeCounts{moveSeries(moveMachine): 1, moveSeries(moveBinding): 0})
		if move := moveOf(t, rig, sessionID); move.kind != moveMachine {
			t.Fatalf("the relay of %s judged %+v, want a machine move", sessionID, move)
		}
	})
}
