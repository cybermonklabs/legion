package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	copiesHolder      = "ses_copies_holder"
	copiesTaker       = "ses_copies_taker"
	copiesRole        = "copies-role"
	copiesOther       = "copies-other"
	copiesSender      = "ses_copies_sender"
	copiesReadMark    = "read by the holder: "
	copiesStoredApart = 10 * time.Millisecond
)

var errCopiesRelayCopyHeld = errors.New("this row holds the session relay's own copy back, so every copy the new holder receives is the takeover pass's")

func copiesRelayCopyHeld(role string) func(string, uint64) error {
	return func(of string, _ uint64) error {
		if of == role {
			return errCopiesRelayCopyHeld
		}
		return nil
	}
}

type copiesClock struct {
	mu     sync.Mutex
	pinned time.Time
}

func (c *copiesClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pinned.IsZero() {
		return time.Now()
	}
	return c.pinned
}

func (c *copiesClock) pin(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pinned = at
}

func (c *copiesClock) unpin() {
	c.pin(time.Time{})
}

type copiesRig struct {
	*relayRig
	ctx           context.Context
	sessionClock  *stateClock
	listenerClock *copiesClock
}

func newCopiesRig(t *testing.T) *copiesRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	sessionClock := &stateClock{}
	consumers := newSessionConsumerRigAt(t, client, url, sessionClock.Now, session.WithSessionTTL(2*session.GoneHorizon))
	listenerClock := &copiesClock{}
	consumers.deps.delivery.now = listenerClock.Now
	consumers.harness.config.now = listenerClock.Now
	consumers.deps.confirmed = newConfirmedRecord(t)
	holdRouteBounds(consumers.deps)
	consumers.deps.known = openKnownSessionsOn(t, client.Conn, time.Now)
	consumers.deps.delivery.known = consumers.deps.known
	consumers.harness.config.known = consumers.deps.known
	holdRigDeliveryBounds(t, consumers)
	relays, err := startSessionRelays(consumers.deps.consumers, *consumers.deps.delivery)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	relays.pauseFirst, relays.pauseMax, relays.receiptWait = relayPauseFirst, relayPauseMax, relayReceiptWait
	relays.clock = newRelayBounds()
	relays.setOwned(true)
	return &copiesRig{
		relayRig:      &relayRig{sessionConsumerRig: consumers, relays: relays, url: url},
		ctx:           testwait.Context(t),
		sessionClock:  sessionClock,
		listenerClock: listenerClock,
	}
}

func copiesHolderAnswer(frame relayedFrame) []string {
	if strings.HasPrefix(frame.item.PayloadSummary, copiesReadMark) {
		return []string{relayReplyReceived, relayReplyDone}
	}
	return []string{relayReplyReceived}
}

func startCopiesStandIn(t *testing.T, url, sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, url, sessionID, answer)
	t.Cleanup(func() {
		standIn.silent.Store(true)
		if err := standIn.conn.Drain(); err == nil {
			testwait.Eventually(t, "the connection of "+sessionID+"'s process to close once drained", standIn.conn.IsClosed)
		}
	})
	return standIn
}

func (rig *copiesRig) startHolder(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, sessionID, copiesHolderAnswer)
	rig.register(t, sessionID, nil)
	return standIn
}

func (rig *copiesRig) startTaker(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID, nil)
	return standIn
}

func (rig *copiesRig) crash(t *testing.T, sessionID string, standIn *sessionStandIn) {
	t.Helper()
	standIn.silent.Store(true)
	standIn.close()
	awaitNoRelaySubscriber(t, rig.url, sessionID)
}

func (rig *copiesRig) claim(t *testing.T, sessionID, role string, soft bool) {
	t.Helper()
	grantRoleClaim(t, rig.mux, sessionID, role, "", soft)
}

func (rig *copiesRig) publish(t *testing.T, role, sender, message, holder string) string {
	t.Helper()
	body, err := json.Marshal(roleMessage(role, sender, message))
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(body)))
	var answer struct {
		EventID string `json:"event_id"`
		Holder  string `json:"holder"`
		Kept    bool   `json:"kept"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish answer %s: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusOK || answer.Holder != holder || answer.Kept || answer.EventID == "" {
		t.Fatalf("publish %q to role %s: status %d, body %s; want 200 stored for its holder %s", message, role, recorder.Code, recorder.Body.String(), holder)
	}
	return answer.EventID
}

func (rig *copiesRig) sendToSession(t *testing.T, sessionID string) string {
	t.Helper()
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	return item.EventID
}

func (rig *copiesRig) stored(t *testing.T, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopesFrom(t, rig.ctx, rig.harness.client, subject, 1)
}

func copiesStoredEvent(held []storedEnvelope, eventID string) (storedEnvelope, bool) {
	for _, message := range held {
		if message.item.EventID == eventID {
			return message, true
		}
	}
	return storedEnvelope{}, false
}

func (rig *copiesRig) keptCopiesOf(t *testing.T, role, eventID string) int {
	t.Helper()
	return copiesOf(rig.stored(t, bus.KeptRoleSubject(role)), eventID)
}

func (rig *copiesRig) resumeRecord(t *testing.T, sessionID string) (bus.SessionResumeRecord, bool) {
	t.Helper()
	stored, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.SessionResumeSubject(sessionID))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return bus.SessionResumeRecord{}, false
	}
	if err != nil {
		t.Fatalf("read %s's resume record: %v", sessionID, err)
	}
	var record bus.SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		t.Fatalf("decode %s's resume record %s: %v", sessionID, stored.Data, err)
	}
	return record, true
}

func copiesSeqs(t *testing.T, frames []relayedFrame, eventIDs ...string) map[string]uint64 {
	t.Helper()
	seqs := map[string]uint64{}
	for _, frame := range frames {
		seqs[frame.item.EventID] = frame.seq
	}
	for _, eventID := range eventIDs {
		if seqs[eventID] == 0 {
			t.Fatalf("the holder's process received no frame of %s: %v", eventID, frameEvents(frames))
		}
	}
	return seqs
}

func (rig *copiesRig) requireUnacknowledged(t *testing.T, sessionID string, seqs map[string]uint64, eventIDs ...string) {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read %s's consumer: %v; want it standing", sessionID, err)
	}
	for _, eventID := range eventIDs {
		if info.AckFloor.Stream >= seqs[eventID] {
			t.Errorf("%s's consumer acknowledged everything through %d, so event %s at %d among it; want it held", sessionID, info.AckFloor.Stream, eventID, seqs[eventID])
		}
	}
}

type copiesReceived map[string]int

func (r copiesReceived) missing(want []string) []string {
	var missing []string
	for _, eventID := range want {
		if r[eventID] == 0 {
			missing = append(missing, eventID)
		}
	}
	return missing
}

func (r copiesReceived) take(t *testing.T, standIn *sessionStandIn, what string) {
	t.Helper()
	frame := testwait.Receive(t, fmt.Sprintf("%s; received so far, by event id: %v", what, r), standIn.frames)
	r[frame.item.EventID]++
}

func (r copiesReceived) drain(standIn *sessionStandIn) {
	for {
		select {
		case frame := <-standIn.frames:
			r[frame.item.EventID]++
		default:
			return
		}
	}
}

func (rig *relayRig) handoverIdle(role string) bool {
	return rig.deps.delivery.roleKeepDrains.idle(role)
}

func (rig *copiesRig) watch(t *testing.T, standIn *sessionStandIn, sessionID, role string, want ...string) copiesReceived {
	t.Helper()
	received := copiesReceived{}
	for missing := received.missing(want); len(missing) > 0; missing = received.missing(want) {
		received.take(t, standIn, fmt.Sprintf("%s to receive each of %v; missing %v", sessionID, want, missing))
	}
	rig.throughHandover(t, standIn, sessionID, role, received)
	t.Logf("%s received, by event id: %v", role, received)
	return received
}

func (rig *copiesRig) throughHandover(t *testing.T, standIn *sessionStandIn, sessionID, role string, received copiesReceived) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("no handover of role %s to run on the listener, so a copy one forwards to %s later is counted", role, sessionID), func() bool {
		received.drain(standIn)
		return rig.handoverIdle(role)
	})
	after := rig.sendToSession(t, sessionID)
	for received[after] == 0 {
		received.take(t, standIn, fmt.Sprintf("%s to receive the message %s to itself, stored once no handover of role %s ran", sessionID, after, role))
	}
	delete(received, after)
}

func (rig *relayRig) awaitHandoverIdle(t *testing.T, role string) {
	t.Helper()
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
}

func (rig *relayRig) awaitHandoverReceived(t *testing.T, role, holder string, heard *heardFrames) {
	t.Helper()
	rig.awaitHandoverIdle(t, role)
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(holder))
	heard.awaitEach(t, fmt.Sprintf("%s to receive the message %s to itself, stored once no handover of role %s ran", holder, item.EventID, role), item.EventID)
}

func (rig *copiesRig) returnAndReceive(t *testing.T, sessionID string, want ...string) copiesReceived {
	t.Helper()
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	standIn := startCopiesStandIn(t, rig.url, sessionID, func(relayedFrame) []string { return []string{relayReplyReceived} })
	rig.register(t, sessionID, map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-returned-" + sessionID}})
	received := copiesReceived{}
	for missing := received.missing(want); len(missing) > 0; missing = received.missing(want) {
		received.take(t, standIn, fmt.Sprintf("%s, registered again, to be handed each of %v; missing %v", sessionID, want, missing))
	}
	return received
}

func copiesSignal(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

func (rig *copiesRig) sweepPass() {
	sweepOnce(rig.ctx, *rig.deps.delivery)
}

func copiesRequireEach(t *testing.T, received copiesReceived, who string, eventIDs ...string) {
	t.Helper()
	if missing := received.missing(eventIDs); len(missing) > 0 {
		t.Errorf("%s received none of %v; it received %v; want each of %v at least once", who, missing, received, eventIDs)
	}
}

func copiesRequireNone(t *testing.T, received copiesReceived, who string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := received[eventID]; n != 0 {
			t.Errorf("%s received event %s %d times; want none", who, eventID, n)
		}
	}
}

// A holder of role R crashes inside its live window, and a different session B takes R. Each
// role message of R stored for the holder that its consumer had not acknowledged reaches B at
// least once, counted by event id over a watch that outlasts the claim's handover; B receives no
// message the holder acknowledged, no role message of another role S the holder keeps, and no
// message to the holder itself, and the holder's consumer still holds those.
//
// Every message reaches the holder's own subject as production stores it: a role message
// through the publish route, while the holder is the role's live holder, a message to the session
// on that subject, and a role-lane forward through the role lane's handler. The holder's process
// is a stand-in that answers each frame received, and done to the ones it read; a crash closes
// its connection. The session relay's own copy of a frame whose role another session holds is
// held back in each row where the holder's relay runs (copiesRelayCopyHeld), so what B receives
// is what the takeover passes copied.
//
// The case rows fail at main, where no copy is made and B receives none of the role messages;
// the control rows - what B must not receive, what the holder's consumer still holds, what is
// not copied and the dead letter that is not sent - pass there and with the change. Row 5 as the
// verification writes it holds only controls; its case is the role message stored inside the
// hour before the same takeover, which reaches B, so the row shows the pass ran. Row 8 stores on
// the holder's subject a role message of every shape a reader of JSON can read wrongly
// (roleFramesOfEveryShape) and messages whose role no read can tell
// (framesNoReadCanTellTheRoleOf): the pass copies each of the first, which reaches B once, and
// none of the second.
func TestADifferentSessionThatTakesARoleReceivesTheUnreadRoleMessages(t *testing.T) {
	t.Parallel()
	t.Run("1 an outright claim by a different session after the holder crashed inside its live window", func(t *testing.T) {
		t.Parallel()
		copiesUnreadRoleMessagesRow(t, false)
	})

	t.Run("2 a soft claim by a different session after the holder's renewal lapsed", func(t *testing.T) {
		t.Parallel()
		copiesUnreadRoleMessagesRow(t, true)
	})

	t.Run("4 more than roleKeepScanMax messages to the session with role messages of the role behind them", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(copiesRole)})
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		ahead := roleKeepScanMax + 50
		for range ahead {
			rig.sendToSession(t, copiesHolder)
		}
		var behind []string
		for i := range 3 {
			behind = append(behind, rig.publish(t, copiesRole, "", fmt.Sprintf("a role message behind %d messages to the session, %d", ahead, i+1), copiesHolder))
		}
		copiesSeqs(t, receiveFrames(t, holder, ahead+len(behind)), behind...)
		rig.crash(t, copiesHolder, holder)

		taker := rig.startTaker(t, copiesTaker)
		rig.claim(t, copiesTaker, copiesRole, false)
		received := rig.watch(t, taker, copiesTaker, copiesRole, behind...)

		t.Run("case: each role message reaches the new holder", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, behind...)
		})
	})

	t.Run("5 a role message stored more than roleKeepWindow before the takeover", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		old := rig.publish(t, copiesRole, copiesSender, "a role message stored more than an hour before the takeover", copiesHolder)
		agent := contracts.LegacyAgentSubject(copiesHolder)
		oldStored, okOld := copiesStoredEvent(rig.stored(t, agent), old)
		if !okOld {
			t.Fatalf("the holder's subject holds no message %s once the publish route answered", old)
		}
		apart := oldStored.at.Add(copiesStoredApart)
		testwait.Eventually(t, fmt.Sprintf("the wall clock to pass %v, %s after the old message's store time", apart, copiesStoredApart), func() bool {
			return !time.Now().Before(apart)
		})
		fresh := rig.publish(t, copiesRole, copiesSender, "a role message stored inside the hour before the takeover", copiesHolder)
		copiesSeqs(t, receiveFrames(t, holder, 2), old, fresh)
		rig.crash(t, copiesHolder, holder)

		held := rig.stored(t, agent)
		oldStored, okOld = copiesStoredEvent(held, old)
		freshStored, okFresh := copiesStoredEvent(held, fresh)
		if !okOld || !okFresh || freshStored.at.Sub(oldStored.at) < copiesStoredApart {
			t.Fatalf("the holder's subject holds the old message at %v (%v) and the fresh one at %v (%v); want both, %s or more apart", oldStored.at, okOld, freshStored.at, okFresh, copiesStoredApart)
		}
		takeoverAt := oldStored.at.Add(freshStored.at.Sub(oldStored.at) / 2).Add(roleKeepWindow)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
			relayCopy: copiesRelayCopyHeld(copiesRole),
			beforeClaimTry: func(role, _ string) error {
				if role == copiesRole {
					rig.listenerClock.unpin()
				}
				return nil
			},
		})
		taker := rig.startTaker(t, copiesTaker)
		rig.listenerClock.pin(takeoverAt)
		rig.claim(t, copiesTaker, copiesRole, false)
		rig.listenerClock.unpin()
		received := rig.watch(t, taker, copiesTaker, copiesRole, fresh)
		rig.sweepPass()
		rig.throughHandover(t, taker, copiesTaker, copiesRole, received)

		t.Run("case: the role message stored inside the hour before the takeover reaches the new holder", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, fresh)
		})
		t.Run("control: the role message stored more than roleKeepWindow before the takeover is not copied", func(t *testing.T) {
			copiesRequireNone(t, received, copiesTaker, old)
			if copies := rig.keptCopiesOf(t, copiesRole, old); copies != 0 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want none", copiesRole, copies, old)
			}
		})
		t.Run("control: no dead letter is sent", func(t *testing.T) {
			subject := contracts.LegacyAgentSubject(copiesSender)
			for _, message := range rig.stored(t, subject) {
				t.Errorf("the stream holds %s (dedupe key %q, %q) on the sender's subject %s; want no dead letter", message.item.EventID, message.item.DedupeKey, message.item.PayloadSummary, subject)
			}
		})
	})

	t.Run("6 the previous holder's consumer was deleted at a clean deregistration after it acknowledged two role messages", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		read := []string{
			rig.publish(t, copiesRole, "", copiesReadMark+"the first role message the holder acknowledged", copiesHolder),
			rig.publish(t, copiesRole, "", copiesReadMark+"the second role message the holder acknowledged", copiesHolder),
		}
		var unread []string
		for i := range 3 {
			unread = append(unread, rig.publish(t, copiesRole, "", fmt.Sprintf("unread role message %d", i+1), copiesHolder))
		}
		seqs := copiesSeqs(t, receiveFrames(t, holder, 5), append(read, unread...)...)
		awaitAckState(t, rig.consumers, copiesHolder, len(unread), seqs[read[1]])
		rig.deregister(t, copiesHolder, "")
		holder.close()
		rig.awaitNoConsumer(t, copiesHolder)
		record, recorded := rig.resumeRecord(t, copiesHolder)
		if !recorded || record.Floor != seqs[read[1]] || record.StreamID != rig.streamID(t) {
			t.Fatalf("%s's resume record is %+v (recorded %v); want the floor %d of the stream %s", copiesHolder, record, recorded, seqs[read[1]], rig.streamID(t))
		}

		taker := rig.startTaker(t, copiesTaker)
		rig.claim(t, copiesTaker, copiesRole, false)
		received := rig.watch(t, taker, copiesTaker, copiesRole, unread...)

		t.Run("case: the new holder receives each role message the previous holder did not acknowledge", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, unread...)
		})
		t.Run("control: the new holder receives neither of the two the previous holder acknowledged", func(t *testing.T) {
			copiesRequireNone(t, received, copiesTaker, read...)
		})
	})

	t.Run("6b the previous holder's consumer was removed by the server with no resume record", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		passWrote := make(chan struct{}, 1)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
			beforeRecordWrite: func(role, previous string, _ uint64, _ bool) {
				if role == copiesRole && previous == copiesHolder {
					copiesSignal(passWrote)
				}
			},
		})
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		read := rig.publish(t, copiesRole, "", copiesReadMark+"the role message the holder acknowledged", copiesHolder)
		var unread []string
		for i := range 2 {
			unread = append(unread, rig.publish(t, copiesRole, "", fmt.Sprintf("unread role message %d", i+1), copiesHolder))
		}
		seqs := copiesSeqs(t, receiveFrames(t, holder, 3), append([]string{read}, unread...)...)
		awaitAckState(t, rig.consumers, copiesHolder, len(unread), seqs[read])
		rig.crash(t, copiesHolder, holder)
		name, _ := bus.SessionConsumerName(copiesHolder)
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatalf("delete %s's consumer %s: %v", copiesHolder, name, err)
		}
		rig.awaitNoConsumer(t, copiesHolder)
		if record, recorded := rig.resumeRecord(t, copiesHolder); recorded {
			t.Fatalf("%s has a resume record %+v; want none", copiesHolder, record)
		}

		taker := rig.startTaker(t, copiesTaker)
		rig.claim(t, copiesTaker, copiesRole, false)
		testwait.Receive(t, fmt.Sprintf("a takeover pass of %s from %s to write its record once the claim landed", copiesRole, copiesHolder), passWrote)
		rig.awaitHandoverIdle(t, copiesRole)
		rig.sweepPass()
		all := append([]string{read}, unread...)
		received := rig.watch(t, taker, copiesTaker, copiesRole, all...)

		t.Run("case: every role message of the last hour reaches the new holder, the one the previous holder read included", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, all...)
		})
	})

	t.Run("7 the read of the previous holder's consumer is refused", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		var refusing atomic.Bool
		refusing.Store(true)
		refused := make(chan struct{}, 1)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
			relayCopy: copiesRelayCopyHeld(copiesRole),
			floorRead: func(previous string) error {
				if previous != copiesHolder || !refusing.Load() {
					return nil
				}
				copiesSignal(refused)
				return fmt.Errorf("the row refuses the read of %s's session consumer: %w", previous, bus.ErrConsumerNotGranted)
			},
		})
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		var unread []string
		for i := range 3 {
			unread = append(unread, rig.publish(t, copiesRole, "", fmt.Sprintf("unread role message %d", i+1), copiesHolder))
		}
		copiesSeqs(t, receiveFrames(t, holder, 3), unread...)
		rig.crash(t, copiesHolder, holder)

		taker := rig.startTaker(t, copiesTaker)
		rig.claim(t, copiesTaker, copiesRole, false)
		testwait.Receive(t, fmt.Sprintf("a takeover pass of %s to read %s's consumer, and meet the refused read, once the claim landed", copiesRole, copiesHolder), refused)
		rig.awaitHandoverIdle(t, copiesRole)
		first := copiesReceived{}
		rig.throughHandover(t, taker, copiesTaker, copiesRole, first)

		t.Run("control: the claim's pass, its read refused, copies nothing", func(t *testing.T) {
			copiesRequireNone(t, first, copiesTaker, unread...)
			for _, eventID := range unread {
				if copies := rig.keptCopiesOf(t, copiesRole, eventID); copies != 0 {
					t.Errorf("role %s's kept lane holds %d copies of %s after the refused pass; want none", copiesRole, copies, eventID)
				}
			}
		})

		refusing.Store(false)
		rig.sweepPass()
		received := rig.watch(t, taker, copiesTaker, copiesRole, unread...)

		t.Run("case: the sweep's next pass, with the read allowed, copies them and the new holder receives each", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, unread...)
		})
	})

	t.Run("8 role messages a strict read refuses or misreads, and messages whose role no read can tell, all unread by the holder", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(copiesRole)})
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		rig.crash(t, copiesHolder, holder)
		readable := roleFramesOfEveryShape(t, copiesRole)
		unreadable := framesNoReadCanTellTheRoleOf(t)
		later := laterRoleMessage(t, copiesRole)
		rig.storeFrames(t, copiesHolder, readable)
		rig.storeFrames(t, copiesHolder, unreadable)
		rig.storeFrames(t, copiesHolder, []markedFrame{later})

		taker := hearMarks(t, rig.url, copiesTaker)
		rig.register(t, copiesTaker, nil)
		rig.claim(t, copiesTaker, copiesRole, false)
		taker.awaitEachMark(t, copiesTaker+" to receive every role message once it claimed "+copiesRole, readable...)
		taker.awaitEachMark(t, fmt.Sprintf("%s to receive %q, stored after the others, once it claimed %s", copiesTaker, later, copiesRole), later)
		rig.awaitHandoverReceived(t, copiesRole, copiesTaker, taker)

		for _, frame := range readable {
			t.Run("case: "+frame.shape+" reaches the new holder once", func(t *testing.T) {
				if n := taker.countMark(frame.mark); n != 1 {
					t.Errorf("%s received %q %d times; want once: it received %v", copiesTaker, frame, n, taker.allMarks())
				}
				taker.requireIssuedAt(t, copiesTaker, frame)
				if marked, _ := keptMarks(t, rig.harness.client, copiesRole, frame.mark); marked != 1 {
					t.Errorf("role %s's kept lane holds %d copies of %q; want exactly one", copiesRole, marked, frame)
				}
			})
		}
		for _, frame := range unreadable {
			t.Run("control: "+frame.shape+" is not copied, and the new holder does not receive it", func(t *testing.T) {
				if n := taker.countMark(frame.mark); n != 0 {
					t.Errorf("%s received %q %d times; want none", copiesTaker, frame, n)
				}
				if marked, _ := keptMarks(t, rig.harness.client, copiesRole, frame.mark); marked != 0 {
					t.Errorf("role %s's kept lane holds %d copies of %q; want none", copiesRole, marked, frame)
				}
			})
		}
	})
}

func copiesUnreadRoleMessagesRow(t *testing.T, soft bool) {
	rig := newCopiesRig(t)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(copiesRole)})
	holder := rig.startHolder(t, copiesHolder)
	rig.claim(t, copiesHolder, copiesRole, false)
	rig.claim(t, copiesHolder, copiesOther, false)
	read := rig.publish(t, copiesRole, "", copiesReadMark+"the role message the holder acknowledged", copiesHolder)
	other := rig.publish(t, copiesOther, "", "a role message of the other role the holder keeps", copiesHolder)
	direct := []string{rig.sendToSession(t, copiesHolder), rig.sendToSession(t, copiesHolder)}
	var unread []string
	for i := range 3 {
		unread = append(unread, rig.publish(t, copiesRole, "", fmt.Sprintf("unread role message %d", i+1), copiesHolder))
	}
	kept := append([]string{other}, direct...)
	seqs := copiesSeqs(t, receiveFrames(t, holder, 7), append(append([]string{read}, kept...), unread...)...)
	awaitAckState(t, rig.consumers, copiesHolder, len(kept)+len(unread), seqs[read])
	rig.crash(t, copiesHolder, holder)

	if soft {
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
		if _, state := rig.harness.sessions.Lookup(copiesHolder); state != session.Unresponsive {
			t.Fatalf("%s reads %s past its live window; want %s", copiesHolder, state, session.Unresponsive)
		}
	}
	taker := rig.startTaker(t, copiesTaker)
	rig.claim(t, copiesTaker, copiesRole, soft)
	received := rig.watch(t, taker, copiesTaker, copiesRole, unread...)

	t.Run("case: the new holder receives each of the three unread role messages at least once", func(t *testing.T) {
		copiesRequireEach(t, received, copiesTaker, unread...)
	})
	t.Run("control: the new holder receives neither the acknowledged role message, nor the other role's message, nor the two messages to the session, and the role's kept lane holds no copy of them", func(t *testing.T) {
		copiesRequireNone(t, received, copiesTaker, append([]string{read}, kept...)...)
		for _, eventID := range append([]string{read}, kept...) {
			if copies := rig.keptCopiesOf(t, copiesRole, eventID); copies != 0 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want none", copiesRole, copies, eventID)
			}
		}
	})
	t.Run("control: the previous holder's consumer still holds the other role's message and the two messages to the session", func(t *testing.T) {
		rig.requireUnacknowledged(t, copiesHolder, seqs, kept...)
		back := rig.returnAndReceive(t, copiesHolder, kept...)
		copiesRequireEach(t, back, copiesHolder+", registered again,", kept...)
	})
}
