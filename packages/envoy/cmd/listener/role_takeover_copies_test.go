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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// copiesHolder is the role's holder whose process stops (A), copiesTaker the different
	// session that takes the role from it (B), copiesRole the role it takes (R) and copiesOther a
	// role the holder keeps (S).
	copiesHolder = "ses_copies_holder"
	copiesTaker  = "ses_copies_taker"
	copiesRole   = "copies-role"
	copiesOther  = "copies-other"
	// copiesSender is the session a row's role messages name as their sender: a dead letter of
	// one of them would be stored on its own subject.
	copiesSender = "ses_copies_sender"
	// copiesReadMark begins the text of a role message the holder's stand-in acknowledges
	// (copiesHolderAnswer): a message the holder read.
	copiesReadMark = "read by the holder: "
	// copiesStoredApart is how far apart, on the clock the stream stamps them by, row 5 stores its
	// two role messages: more than a millisecond, the claim time's resolution, so the claim's
	// moment falls between their two hours.
	copiesStoredApart = 10 * time.Millisecond
)

// errCopiesRelayCopyHeld is what the session relay's own copy of a frame answers in these rows
// (copiesRelayCopyHeld).
var errCopiesRelayCopyHeld = errors.New("this row holds the session relay's own copy back, so every copy the new holder receives is the takeover pass's")

// copiesRelayCopyHeld is the relayCopy seam of a row about the takeover copy alone. The session
// relay copies a frame of role from a session whose role another session holds
// (sessionRelays.takeOverFrame); here that copy is refused, so the relay gives each such frame
// back to the server, and what the new holder receives is what the claim's pass and the sweep's
// passes copied (runTakeoverPasses). The relay's copy is the one-deliverer check's to show. The
// new holder's own frames are not touched: the claim names it, and a frame whose role's claim
// names its session is delivered with no copy.
func copiesRelayCopyHeld(role string) func(string, uint64) error {
	return func(of string, _ uint64) error {
		if of == role {
			return errCopiesRelayCopyHeld
		}
		return nil
	}
}

// copiesClock is the listener's clock (listenerDeliveryHandlerConfig.now): the wall clock, or the
// instant a row pins it to while a claim writes its takeover record.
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

// copiesRig is a relayRig - the listener's /v1 routes, its session consumers relayed to the
// stand-ins of the sessions it serves as main relays them - with two clocks a row can move: the
// session registry's (sessionClock), held at stream creation until a row advances it, which judges
// a record live, unresponsive or gone on the compiled windows, and the listener's (listenerClock),
// which the relays copy when they start, so it is set before they do (startSessionRelays).
// The bounds of the listener's configuration - the write window of a takeover or handover record,
// the read bound of a claim and of a session's
// record, a keep's, a holder resolution's and a handover's windows - hold on a third clock, which
// nothing moves (holdRigDeliveryBounds), while the configuration's pauses run on the real clock;
// it too is set before the relays start. The routes' own bounds hold the same way (holdRouteBounds). The
// session bucket keeps a record past the gone horizon, as a deployment does, so a holder past the
// live window reads unresponsive and keeps its claim.
type copiesRig struct {
	*relayRig
	// ctx is the context of the sweeps a row runs (sweepPass): the test binary's deadline less the
	// shared wait's margin (testwait.Context), ended with the row.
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
	sessionClock := streamCreatedClock(t, client)
	consumers := newSessionConsumerRigOn(t, client, url, session.WithSessionTTL(2*session.GoneHorizon), session.WithSessionClock(sessionClock.Now))
	listenerClock := &copiesClock{}
	// The routes read the deps they were built over at each request, so the clocks and the
	// publish route's confirmation record set here are the ones they use. Their bounds hold on a
	// clock nothing moves (holdRouteBounds).
	consumers.deps.delivery.now = listenerClock.Now
	consumers.harness.config.now = listenerClock.Now
	consumers.deps.confirmed = newConfirmedRecord(t)
	holdRouteBounds(consumers.deps)
	// The known-session store is open, as main always opens one: a claim naming the session it
	// replaces hands that session's messages over only on its record (handoverRefusal), and each
	// pass of the handover record holds the two sessions to it again (handoverStands).
	consumers.deps.known = openKnownSessionsOn(t, client.Conn, time.Now)
	consumers.deps.delivery.known = consumers.deps.known
	consumers.harness.config.known = consumers.deps.known
	// The configuration's own bounds hold on a clock nothing moves, in the routes' copy and the
	// harness's, set once every other seam is and before the relays take their copy.
	holdRigDeliveryBounds(t, consumers)
	relays, err := startSessionRelays(consumers.deps.consumers, *consumers.deps.delivery)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	// Set before the first relay starts, which gaining the binding is what does.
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

// copiesHolderAnswer is how the holder's process answers its frames: received to each, so the
// relay never takes it for unreachable, and done as well to a frame whose text begins
// copiesReadMark, so its consumer acknowledges that one and holds every other unacknowledged.
func copiesHolderAnswer(frame relayedFrame) []string {
	if strings.HasPrefix(frame.item.PayloadSummary, copiesReadMark) {
		return []string{relayReplyReceived, relayReplyDone}
	}
	return []string{relayReplyReceived}
}

// startCopiesStandIn is startSessionStandIn whose stand-in answers nothing more, and whose
// connection drains, once t ends and before the stand-in's own cleanup closes that connection: a
// frame that arrives as a row ends - the holder's consumer goes on handing out what it holds - is
// taken with no reply, so no callback writes to a closed connection or reports to a test that has
// ended.
func startCopiesStandIn(t *testing.T, url, sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, url, sessionID, answer)
	t.Cleanup(func() {
		standIn.silent.Store(true)
		if err := standIn.conn.Drain(); err == nil {
			testwait.Until(t, "the connection of "+sessionID+"'s process to close once drained", func() (bool, bool) {
				closed := standIn.conn.IsClosed()
				return closed, closed
			})
		}
	})
	return standIn
}

// startHolder starts sessionID's process, a stand-in on its relay subject answering as
// copiesHolderAnswer does, and registers it in consumer mode through the listener's own route.
func (rig *copiesRig) startHolder(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, sessionID, copiesHolderAnswer)
	rig.register(t, sessionID, nil)
	return standIn
}

// startTaker starts sessionID's process, a stand-in that writes every frame it receives (done),
// and registers it in consumer mode.
func (rig *copiesRig) startTaker(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID, nil)
	return standIn
}

// crash stops sessionID's process as a crash stops it: its stand-in's connection closes and it
// registers no more, so its record stays as it last wrote it, inside the live window.
func (rig *copiesRig) crash(t *testing.T, sessionID string, standIn *sessionStandIn) {
	t.Helper()
	standIn.silent.Store(true)
	standIn.close()
	awaitNoRelaySubscriber(t, rig.url, sessionID)
}

// claim has sessionID claim role through POST /v1/roles/set, outright or soft, and fails the row
// unless it is granted.
func (rig *copiesRig) claim(t *testing.T, sessionID, role string, soft bool) {
	t.Helper()
	grantRoleClaim(t, rig.mux, sessionID, role, "", soft)
}

// publish publishes message to role's topic through the publish route, from sender (none when it
// is empty), and returns its event id. It fails the row unless the route answered 200 naming
// holder and stored the message for it, on holder's own subject.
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

// sendToSession stores a message to sessionID itself on its own subject, as a send stores one,
// and returns its event id.
func (rig *copiesRig) sendToSession(t *testing.T, sessionID string) string {
	t.Helper()
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	return item.EventID
}

// stored is every message the stream holds on subject, in stream order (storedEnvelopesFrom).
func (rig *copiesRig) stored(t *testing.T, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopesFrom(t, rig.ctx, rig.harness.client, subject, 1)
}

// copiesStoredEvent is the message of eventID among held, and whether held has one.
func copiesStoredEvent(held []storedEnvelope, eventID string) (storedEnvelope, bool) {
	for _, message := range held {
		if message.item.EventID == eventID {
			return message, true
		}
	}
	return storedEnvelope{}, false
}

// keptCopiesOf is how many copies of eventID role's kept lane holds.
func (rig *copiesRig) keptCopiesOf(t *testing.T, role, eventID string) int {
	t.Helper()
	return copiesOf(rig.stored(t, bus.KeptRoleSubject(role)), eventID)
}

// resumeRecord is the floor the listener recorded for sessionID's consumer when it deleted it
// (the session resume lane), and whether the stream holds one.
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

// copiesSeqs is the stream sequence of each frame's event, failing the row unless frames carry
// each of eventIDs.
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

// requireUnacknowledged fails the row unless sessionID's consumer stands and has acknowledged none
// of eventIDs: its ack floor is below each one's stream sequence (seqs).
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

// copiesReceived counts the frames a session received, by event id.
type copiesReceived map[string]int

// missing is each of want the session has not received.
func (r copiesReceived) missing(want []string) []string {
	var missing []string
	for _, eventID := range want {
		if r[eventID] == 0 {
			missing = append(missing, eventID)
		}
	}
	return missing
}

// take counts into r the next frame standIn receives, with the test binary's deadline as its only
// bound (testwait.Receive); the failure names what, with what r holds.
func (r copiesReceived) take(t *testing.T, standIn *sessionStandIn, what string) {
	t.Helper()
	frame := testwait.Receive(t, fmt.Sprintf("%s; received so far, by event id: %v", what, r), standIn.frames)
	r[frame.item.EventID]++
}

// drain counts into r every frame standIn has received that r has not counted yet, and returns at
// once.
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

// handoverIdle reports whether no handover of role is under way on this listener
// (roleKeepGuards.idle): none started that has yet to return, and none holding the role's guard,
// which every handover - the claim route's, a keep's, a registration's, the sweep's - holds while
// it runs.
func (rig *relayRig) handoverIdle(role string) bool {
	return rig.deps.delivery.roleKeepDrains.idle(role)
}

// watch counts by event id every frame standIn, sessionID's process, receives: until each of want
// has arrived, then through the role's handover (throughHandover), with the test binary's deadline
// as the only bound of each wait (copiesReceived.take). A row's want are the last messages it
// stored on the previous holder's subject, which a takeover pass copies in stream order and the
// walk forwards in the lane's order, so a copy of an earlier message the row forbids arrives before
// them; and the watch outlasts the handover, so a frame that handover sends after the ones a row
// waits for is counted too. At main, where nothing arrives, the wait for want gives up at that
// deadline, naming each of want still missing.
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

// throughHandover counts into received every frame standIn, sessionID's process, receives until no
// handover of role runs on this listener (testwait.Until), and then until a message stored on
// sessionID's own subject after that has arrived (copiesReceived.take), which it does not count; it
// fails the row when a handover still runs, or that message has not arrived, once the shared wait
// gives up. Every copy a handover forwards to sessionID is stored on that subject
// before the handover ends, and sessionID's relay sends the subject in stream order, so what a row
// counts after it holds every frame any handover so far sent sessionID, with no fixed wait. The
// message is stored only once no handover runs: one stored while a handover still runs could
// arrive before a copy that handover forwards later, which the row would then not count.
func (rig *copiesRig) throughHandover(t *testing.T, standIn *sessionStandIn, sessionID, role string, received copiesReceived) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("no handover of role %s to run on the listener, so a copy one forwards to %s later is counted", role, sessionID), func() (bool, bool) {
		received.drain(standIn)
		idle := rig.handoverIdle(role)
		return idle, idle
	})
	after := rig.sendToSession(t, sessionID)
	for received[after] == 0 {
		received.take(t, standIn, fmt.Sprintf("%s to receive the message %s to itself, stored once no handover of role %s ran", sessionID, after, role))
	}
	delete(received, after)
}

// awaitHandoverIdle waits for no handover of role to run on this listener (awaitKeptHandoversIdle),
// failing the row when one still runs once the shared wait gives up.
func (rig *relayRig) awaitHandoverIdle(t *testing.T, role string) {
	t.Helper()
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
}

// awaitHandoverReceived waits for no handover of role to run on this listener (awaitHandoverIdle),
// then for holder's process (heard) to receive a message stored on holder's own subject after that,
// with the test binary's deadline as its only bound (heardFrames.awaitEach). Every copy a handover
// forwards to holder is stored on that subject before the handover ends, and holder's relay sends
// the subject in stream order, so holder has then received each copy any handover so far
// forwarded it, a copy forwarded twice among them, and a row counts what holder received once this
// returns.
func (rig *relayRig) awaitHandoverReceived(t *testing.T, role, holder string, heard *heardFrames) {
	t.Helper()
	rig.awaitHandoverIdle(t, role)
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(holder))
	heard.awaitEach(t, fmt.Sprintf("%s to receive the message %s to itself, stored once no handover of role %s ran", holder, item.EventID, role), item.EventID)
}

// returnAndReceive registers sessionID again under a new epoch, as its process coming back does,
// with a stand-in that answers each frame received, and returns what its consumer hands it until
// each of want has arrived, with the test binary's deadline as the only bound of each frame's wait
// (copiesReceived.take). The new epoch restarts the relay at the ack floor, which deletes the
// consumer holding the frames the session did not acknowledge and creates it again, so it first
// waits for the consumer's stored state (awaitSessionConsumerStored).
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

// copiesSignal is a seam's signal to the row: a send that never blocks, which a row reads once.
func copiesSignal(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

// sweepPass runs one pass of the kept lane's sweep over the listener's configuration, as the
// sweep's loop runs each (sweepOnce), which also runs the passes of every takeover record that is
// not finished, under the row's context (copiesRig.ctx).
func (rig *copiesRig) sweepPass(t *testing.T) {
	t.Helper()
	sweepOnce(t, rig.ctx, *rig.deps.delivery)
}

// copiesRequireEach fails the row for each of eventIDs who did not receive.
func copiesRequireEach(t *testing.T, received copiesReceived, who string, eventIDs ...string) {
	t.Helper()
	if missing := received.missing(eventIDs); len(missing) > 0 {
		t.Errorf("%s received none of %v; it received %v; want each of %v at least once", who, missing, received, eventIDs)
	}
}

// copiesRequireNone fails the row for each of eventIDs who received.
func copiesRequireNone(t *testing.T, received copiesReceived, who string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := received[eventID]; n != 0 {
			t.Errorf("%s received event %s %d times; want none", who, eventID, n)
		}
	}
}

// copiesHeldForward is the role lane's handler over a copy of the listener's delivery
// configuration whose forward of one event waits, once its publish has started (forwardRole),
// until the row releases it: a forward that resolved the role's holder and that the stream stores
// later.
type copiesHeldForward struct {
	deliver natsgo.MsgHandler
	started chan struct{}
	release func()
}

func (rig *copiesRig) holdRoleLaneForward(t *testing.T, eventID string) copiesHeldForward {
	t.Helper()
	cfg := *rig.deps.delivery
	forward := cfg.forwardRole
	started, released := make(chan struct{}), make(chan struct{})
	var start, release sync.Once
	cfg.forwardRole = func(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		if item.EventID == eventID {
			start.Do(func() { close(started) })
			<-released
		}
		return forward(subject, item, msgID, timeout, keep)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	releaseForward := func() { release.Do(func() { close(released) }) }
	t.Cleanup(releaseForward)
	return copiesHeldForward{deliver: coreNATSDeliveryHandler(cfg), started: started, release: releaseForward}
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

	t.Run("3 a forward that resolved the previous holder before the claim moved and was stored after the claim's pass", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		passWrote := make(chan struct{}, 1)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
			relayCopy: copiesRelayCopyHeld(copiesRole),
			beforeRecordWrite: func(role, previous string, _ uint64, _ bool) {
				if role == copiesRole && previous == copiesHolder {
					copiesSignal(passWrote)
				}
			},
		})
		holder := rig.startHolder(t, copiesHolder)
		rig.claim(t, copiesHolder, copiesRole, false)
		rig.crash(t, copiesHolder, holder)

		// The role lane resolves the holder, which is live, and starts its forward; the forward
		// waits there until the claim's pass and its handover have ended.
		late := listenerTestEnvelope(contracts.RoleTopicPrefix+copiesRole, "copies-late-"+id.New())
		lane := rig.holdRoleLaneForward(t, late.EventID)
		lane.deliver(&natsgo.Msg{Data: marshalListenerEnvelope(t, late)})
		testwait.Receive(t, fmt.Sprintf("the role lane to start its forward of %s to %s", late.EventID, copiesHolder), lane.started)

		taker := rig.startTaker(t, copiesTaker)
		rig.claim(t, copiesTaker, copiesRole, false)
		testwait.Receive(t, fmt.Sprintf("a takeover pass of %s from %s to write its record once the claim landed", copiesRole, copiesHolder), passWrote)
		rig.awaitHandoverIdle(t, copiesRole)
		lane.release()
		agent := contracts.LegacyAgentSubject(copiesHolder)
		testwait.Until(t, fmt.Sprintf("the stream to hold the forward of %s on %s once the role lane went on", late.EventID, agent), func() (bool, bool) {
			_, ok := copiesStoredEvent(rig.stored(t, agent), late.EventID)
			return ok, ok
		})
		// The new holder has received everything the claim's handover sent it once a message to
		// itself, stored after that handover ended, has arrived (throughHandover).
		before := copiesReceived{}
		rig.throughHandover(t, taker, copiesTaker, copiesRole, before)
		if before[late.EventID] != 0 {
			t.Fatalf("%s received %s before the sweep's next pass ran, %v: the row's order did not hold", copiesTaker, late.EventID, before)
		}

		rig.sweepPass(t)
		received := rig.watch(t, taker, copiesTaker, copiesRole, late.EventID)

		t.Run("case: it reaches the new holder by the sweep's next pass", func(t *testing.T) {
			copiesRequireEach(t, received, copiesTaker, late.EventID)
		})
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
		// Probe a separate session's subject until the server itself has stored a later message
		// at least copiesStoredApart after the old one. Neither the role lane nor the sweep reads
		// this subject, and no session follows it.
		agent := contracts.LegacyAgentSubject(copiesHolder)
		oldStored, okOld := copiesStoredEvent(rig.stored(t, agent), old)
		if !okOld {
			t.Fatalf("the holder's subject holds no message %s once the publish route answered", old)
		}
		probe := contracts.LegacyAgentSubject("ses_copies_clock_probe_" + id.New())
		js := rig.harness.client.JS()
		t.Cleanup(func() {
			if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: probe}, natsgo.Context(rig.ctx)); err != nil {
				t.Errorf("remove the server-clock probes on %s: %v", probe, err)
			}
		})
		testwait.Until(t, "the server to store a probe at least "+copiesStoredApart.String()+" after the old role message", func() (time.Time, bool) {
			ack, err := js.Publish(probe, []byte("server-clock probe"), natsgo.Context(rig.ctx))
			if err != nil {
				t.Fatalf("store a server-clock probe on %s: %v", probe, err)
			}
			stored, err := js.GetMsg(bus.Stream, ack.Sequence, natsgo.Context(rig.ctx))
			if err != nil {
				t.Fatalf("read the server-clock probe at stream sequence %d: %v", ack.Sequence, err)
			}
			return stored.Time, stored.Time.Sub(oldStored.at) >= copiesStoredApart
		})
		fresh := rig.publish(t, copiesRole, copiesSender, "a role message stored inside the hour before the takeover", copiesHolder)
		copiesSeqs(t, receiveFrames(t, holder, 2), old, fresh)
		rig.crash(t, copiesHolder, holder)

		// The takeover's time is read on the listener's clock as its record is written
		// (publishTakeover): the clock is pinned one roleKeepWindow after the moment halfway
		// between the two store times, so the old message was stored more than roleKeepWindow
		// before the takeover and the fresh one less, and back on the wall clock before the claim
		// write, so every walk after it judges its copies as production does.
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
		// A walk that drops a copy past its hour sends its dead letter; the sweep's pass is one
		// more walk of the lane, and one more pass of the takeover record.
		rig.sweepPass(t)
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
		// A clean stop: the session deregisters, and its process ends.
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
		// The server's removal of an inactive consumer: a delete of the consumer itself, which
		// records no floor.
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
		// The claim's pass finds neither the consumer nor a record of its floor, writes its record
		// so, and leaves the next read of the consumer to the sweep's next pass, which starts from
		// maxRoleKeepWindow (three hours) before the claim: the floor is unknown. That pass takes the role's guard only
		// once the claim's handover has given it back.
		testwait.Receive(t, fmt.Sprintf("a takeover pass of %s from %s to write its record once the claim landed", copiesRole, copiesHolder), passWrote)
		rig.awaitHandoverIdle(t, copiesRole)
		rig.sweepPass(t)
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
		rig.sweepPass(t)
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
		// Stored once the holder's process stopped, as messages it never read: no process takes
		// them, and its consumer holds each unacknowledged when the takeover's pass reads it.
		readable := roleFramesOfEveryShape(t, copiesRole)
		unreadable := framesNoReadCanTellTheRoleOf(t)
		// Stored after the others, so the takeover's pass copies it after each of them and the
		// walk forwards it after each of their copies (laterRoleMessage).
		later := laterRoleMessage(t, copiesRole)
		rig.storeFrames(t, copiesHolder, readable)
		rig.storeFrames(t, copiesHolder, unreadable)
		rig.storeFrames(t, copiesHolder, []markedFrame{later})

		// The new holder's process reads each frame as bytes (hearMarks), so a frame that
		// reached it is counted however little of it an envelope takes.
		taker := hearMarks(t, rig.url, copiesTaker)
		rig.register(t, copiesTaker, nil)
		rig.claim(t, copiesTaker, copiesRole, false)
		taker.awaitEachMark(t, copiesTaker+" to receive every role message once it claimed "+copiesRole, readable...)
		// A second copy of a frame, or a copy of a frame no read can tell the role of, can reach
		// the new holder after the first copy of every role message has, so the counts below are
		// read once it received the role message stored after them all, which reaches it after
		// any such copy the pass or the walk made before that message's, and then a message to
		// itself stored once the handover ended, which reaches it after any the handover made
		// later (awaitHandoverReceived).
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

// copiesUnreadRoleMessagesRow is rows 1 and 2. The holder claims R and S; its subject holds, in
// this order, a role message of R it acknowledged, a role message of S, two messages to the
// session and three role messages of R it did not acknowledge; it crashes inside its live window.
// A different session then takes R: outright, or - soft - once the session registry's clock has
// moved the holder past the live window, which a soft claim needs to take a role from another
// session.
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
		// The new holder's own relay copies a role message of S rather than deliver it, since
		// S's claim names the previous holder (sessionRelays.takeOverFrame), so what it receives
		// alone cannot show that the takeover copied nothing but R's role messages; R's kept lane
		// can.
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
