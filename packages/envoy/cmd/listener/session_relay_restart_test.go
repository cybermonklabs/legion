package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errCreateFault is the error the tests' create fault fails a consumer create with.
var errCreateFault = errors.New("create fault injected by the test")

// failCreates makes the next n creates of sessionID's consumer through the rig's session-consumer
// connection (the relay's and the registrations') fail unsent, and returns a channel that hears
// each failure as it happens: by then the restart that made the create has deleted the consumer.
func failCreates(t *testing.T, rig *relayRig, sessionID string, n int) <-chan struct{} {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	failed := make(chan struct{}, n)
	var mu sync.Mutex
	left := n
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(consumer string) error {
		mu.Lock()
		defer mu.Unlock()
		if consumer != name || left == 0 {
			return nil
		}
		left--
		failed <- struct{}{}
		return errCreateFault
	})
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	return failed
}

// awaitCreateFailure waits for the next create failure reported by failCreates.
func awaitCreateFailure(t *testing.T, failed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the relay's restart to reach its create", failed)
}

// errResetFault is the error the tests' RESET fault fails a consumer RESET with.
var errResetFault = errors.New("RESET fault injected by the test")

// failResets makes the next n RESETs of sessionID's consumer through the rig's session-consumer
// connection fail unsent (bus.SessionConsumers.SetResetFault), and returns a channel that hears
// each failure as it happens. A restart of a consumer with a message awaiting an ack RESETs it
// (bus.SessionConsumers.RestartAtFloor), so each such restart fails and leaves the consumer as it
// was.
func failResets(t *testing.T, rig *relayRig, sessionID string, n int) <-chan struct{} {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	failed := make(chan struct{}, n)
	var mu sync.Mutex
	left := n
	consumers := rig.deps.consumers.consumers
	consumers.SetResetFault(func(consumer string) error {
		mu.Lock()
		defer mu.Unlock()
		if consumer != name || left == 0 {
			return nil
		}
		left--
		failed <- struct{}{}
		return errResetFault
	})
	t.Cleanup(func() { consumers.SetResetFault(nil) })
	return failed
}

// awaitResetFailure waits for the next RESET failure reported by failResets.
func awaitResetFailure(t *testing.T, failed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the relay's restart to reach its RESET", failed)
}

// requireNoConsumer fails the test unless sessionID has no consumer.
func requireNoConsumer(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	if info, err := consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s after its restart's create failed: %+v, %v; want it deleted", sessionID, info, err)
	}
}

// sessionWithAHeldFrame registers a session in consumer mode on a new relay rig, has it write one
// frame (done) and then hold the next unwritten (received, no done), as a session mid-turn does,
// so its consumer has a message awaiting an ack and the relay's next restart resets it to its ack
// floor (bus.SessionConsumers.RestartAtFloor). It returns the rig and its fake clock, the session,
// its stand-in, the held frame and the ack floor.
func sessionWithAHeldFrame(t *testing.T, prefix string) (*relayRig, *clocktest.Fake, string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, prefix)
	return rig, fake, sessionID, standIn, held, floor
}

// sessionWithAHeldFrameOn is sessionWithAHeldFrame on rig, a relay rig the caller built and has
// already given its machine's durable binding (sessionRelays.setOwned), so its relays run, for a
// row whose rig needs options of its own. It returns the session, its stand-in, the held frame and
// the ack floor.
func sessionWithAHeldFrameOn(t *testing.T, rig *relayRig, prefix string) (string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	sessionID := prefix + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	var holdNext atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if holdNext.CompareAndSwap(true, false) {
			return []string{relayReplyReceived}
		}
		return answerDone(frame)
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	written, floor := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), written)
	awaitAcked(t, rig.consumers, sessionID, floor)
	holdNext.Store(true)
	held, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 1, floor)
	return sessionID, standIn, held, floor
}

// leavePastTheEnd makes sessionID's consumer one a build from before create clamped every start left
// past the stream's end: through conn, a connection of the test's own, it deletes the consumer and
// creates it again with the configuration it had, starting five past the stream's last sequence.
// No pull of the consumer may be running. A restart then repairs it
// (bus.SessionConsumers.RestartAtFloor): it deletes it and creates it again at that start, which
// create clamps to the stream's first sequence, the sequence leavePastTheEnd returns.
func leavePastTheEnd(t *testing.T, conn *natsgo.Conn, consumers *bus.SessionConsumers, sessionID string) uint64 {
	t.Helper()
	return leavePastTheEndAfter(t, conn, consumers, sessionID, func() {})
}

// leavePastTheEndAfter is leavePastTheEnd with deleted run between its delete of the consumer and its
// create, for a row whose relay pulls the consumer: deleted waits for the relay to hear the delete,
// and the row keeps the restart that follows from reading the consumer until the create has landed.
func leavePastTheEndAfter(t *testing.T, conn *natsgo.Conn, consumers *bus.SessionConsumers, sessionID string, deleted func()) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	info, err := consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream on the test's connection: %v", err)
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read the stream %s: %v", bus.Stream, err)
	}
	state := stream.CachedInfo().State
	config := info.Config
	config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
	config.OptStartSeq = state.LastSeq + 5
	config.OptStartTime = nil
	config.Metadata = maps.Clone(config.Metadata)
	maps.DeleteFunc(config.Metadata, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
	if err := js.DeleteConsumer(ctx, bus.Stream, info.Name); err != nil {
		t.Fatalf("delete the consumer %s: %v", info.Name, err)
	}
	deleted()
	if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
		t.Fatalf("create the consumer %s past the stream's end at %d: %v", info.Name, config.OptStartSeq, err)
	}
	return max(state.FirstSeq, 1)
}

// sessionPastTheEnd registers a session in consumer mode on a new relay rig on a fake clock, which
// holds no durable binding yet, so no relay pulls the session's consumer, and leaves that consumer
// past the stream's end (leavePastTheEnd). It returns the rig, its fake clock, the session, its
// stand-in, which answers every frame done, and the stream's first sequence, where the repair of
// the consumer creates it again. The session's relay starts once the caller gives the rig the
// binding (sessionRelays.setOwned), and its first restart repairs the consumer.
func sessionPastTheEnd(t *testing.T, prefix string) (*relayRig, *clocktest.Fake, string, *sessionStandIn, uint64) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	holdRouteBounds(rig.deps)
	sessionID := prefix + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	// Gaining the binding starts a relay for each session the listener's cache holds for its
	// machine, so the cache holds this one before the caller hands the binding over.
	testwait.Until(t, "the session cache to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := rig.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == rig.relays.machineID
	})
	first := leavePastTheEnd(t, testnats.Connect(t, rig.url), rig.consumers, sessionID)
	return rig, fake, sessionID, standIn, first
}

// requireConsumerStartsAt fails the test unless sessionID's consumer starts at start.
func requireConsumerStartsAt(t *testing.T, consumers *bus.SessionConsumers, sessionID string, start uint64, why string) {
	t.Helper()
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.Config.OptStartSeq != start {
		t.Fatalf("the consumer of %s starts at %d, want %d, %s", sessionID, info.Config.OptStartSeq, start, why)
	}
}

// A repair of a consumer past the stream's end whose create fails after its delete succeeded loses
// nothing: the relay, retrying while it owns the session, creates the consumer again at the start
// the repair read, which create clamps to the stream's first sequence, with no new registration,
// and the session receives every message stored while the consumer was missing, once and in stream
// order. Without the pending start the retry found no consumer and paused the relay until the next
// heartbeat, whose create started at the stream's end.
func TestSessionConsumerRestartWhoseCreateFailsRecreatesTheConsumerAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, first := sessionPastTheEnd(t, "ses_create_failed_")
	agent := contracts.LegacyAgentSubject(sessionID)

	// The repair's first create and its first retry's (1 s on) fail; its second retry, 3 s on,
	// creates.
	failed := failCreates(t, rig, sessionID, 2)
	// The relay's first restart reads the consumer past the stream's end and deletes it.
	rig.relays.setOwned(true)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	var missed []contracts.Envelope
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		missed = append(missed, item)
	}
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry after the failed create", retry)
	fake.Set(retry)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	second := retry.Add(2 * relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's second retry after the failed create", second)
	fake.Set(second)

	requireFrames(t, standIn.receive(t, len(missed)), missed...)
	rig.noneThroughMarker(t, standIn, sessionID)
	requireConsumerStartsAt(t, rig.consumers, sessionID, first, "the stream's first sequence, where create clamps the start the repair read")
}

// A registration that arrives while a repair's failed create left the consumer missing creates it
// at the start that repair read, clamped to the stream's first sequence, not at the stream's end
// (the registration carries no resume point), so the session receives the messages stored
// meanwhile.
func TestSessionConsumerRegistrationWhileARestartLeftNoConsumerCreatesItAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, first := sessionPastTheEnd(t, "ses_registered_in_gap_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 1)
	rig.relays.setOwned(true)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	var backlog []contracts.Envelope
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		backlog = append(backlog, item)
	}
	// The heartbeat creates the missing consumer while the relay's first retry is still armed.
	// The clock stays put; only the heartbeat's wake can end the retry wait.
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry before the next heartbeat", retry)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireConsumerStartsAt(t, rig.consumers, sessionID, first, "the stream's first sequence, where create clamps the start the repair read, not the stream's end")

	requireFrames(t, standIn.receive(t, len(backlog)), backlog...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

// burstSessions is how many sessions TestSessionConsumerBurstOfRestartsDeliversEveryBacklog
// relays: enough that their restarts, all at once at the listener's start, overrun the server
// without relayRestartLimit, and few enough that the test runs in well under 30 s on 2 CPUs.
const burstSessions = 200

// burstFrame is one relay frame a burstStandIn received.
type burstFrame struct {
	sessionID string
	eventID   string
	seq       uint64
}

// burstStandIn answers every relay frame of every session received and done at once on one NATS
// connection, as many plugins in consumer mode do, and records each. Once its test's cleanup has
// begun to close its connection (closed), it reports no answer that close cut short, as
// sessionStandIn does (closedUnder).
type burstStandIn struct {
	frames chan burstFrame
	closed atomic.Bool
}

func startBurstStandIn(t *testing.T, url string, capacity int) *burstStandIn {
	t.Helper()
	conn := testnats.Connect(t, url)
	standIn := &burstStandIn{frames: make(chan burstFrame, capacity)}
	t.Cleanup(func() {
		standIn.closed.Store(true)
		conn.Close()
	})
	prefix := bus.DeliverSubjectPrefix
	if _, err := conn.Subscribe(prefix+"*", func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Errorf("decode a frame on %s: %v", msg.Subject, err)
			return
		}
		seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			t.Errorf("a frame on %s carries stream sequence %q: %v", msg.Subject, msg.Header.Get(bus.RelayHeaderStreamSeq), err)
		}
		for _, reply := range []string{relayReplyReceived, relayReplyDone} {
			if err := conn.Publish(msg.Reply, []byte(reply)); err != nil && !(standIn.closed.Load() && errors.Is(err, natsgo.ErrConnectionClosed)) {
				t.Errorf("reply %s to a frame on %s: %v", reply, msg.Subject, err)
			}
		}
		standIn.frames <- burstFrame{sessionID: strings.TrimPrefix(msg.Subject, prefix), eventID: item.EventID, seq: seq}
	}); err != nil {
		t.Fatalf("subscribe the stand-in to every relay subject: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	return standIn
}

// registerBurst registers every session with the listener on port in consumer mode, a few at a
// time, with no resume point, and fails the test unless each answer says consumer. A session the
// listener refuses with a 503 that may pass of itself (retriedRefusal) is registered again until
// it is answered: the refusal asks the client to try the same route again, so it is no verdict,
// and only the test's deadline limits the retries. Any other answer, another 503 included, is the
// verdict.
func registerBurst(t *testing.T, port int, sessionIDs []string) {
	t.Helper()
	work := make(chan string)
	type answer struct {
		sessionID string
		refused   bool
		err       error
	}
	answers := make(chan answer, len(sessionIDs))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for sessionID := range work {
				refused, err := registerConsumerSession(port, sessionID)
				answers <- answer{sessionID, refused, err}
			}
		})
	}
	for _, sessionID := range sessionIDs {
		work <- sessionID
	}
	close(work)
	wg.Wait()
	close(answers)
	for answer := range answers {
		if !answer.refused {
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			continue
		}
		t.Logf("%v; registering again", answer.err)
		testwait.Until(t, "the listener to answer the registration of "+answer.sessionID+" it refused with a 503", func() (string, bool) {
			refused, err := registerConsumerSession(port, answer.sessionID)
			if !refused && err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(err), !refused
		})
	}
}

// registerConsumerSession registers sessionID with the listener on port in consumer mode. It
// reports a 503 that may pass of itself (retriedRefusal) as refused with that answer, and any
// other answer that is not 200 with consumer delivery, another 503 included, as an error.
func registerConsumerSession(port int, sessionID string) (refused bool, err error) {
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1")))
	if err != nil {
		return false, err
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, fmt.Errorf("register %s: %w", sessionID, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return false, fmt.Errorf("register %s: status %d, answer unreadable: %w", sessionID, response.StatusCode, err)
	}
	if response.StatusCode == http.StatusServiceUnavailable {
		if retriedRefusal(body) {
			return true, fmt.Errorf("register %s: status 503: %s", sessionID, strings.TrimSpace(string(body)))
		}
		return false, fmt.Errorf("register %s: status 503 that is no refusal to try again: %s", sessionID, strings.TrimSpace(string(body)))
	}
	var answer subscribeAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return false, fmt.Errorf("register %s: status %d, answer unreadable: %w", sessionID, response.StatusCode, err)
	}
	if response.StatusCode != http.StatusOK || answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		return false, fmt.Errorf("register %s: status %d, delivery %+v; want 200 in consumer mode", sessionID, response.StatusCode, answer.Delivery)
	}
	return false, nil
}

// retriedRefusal reports whether body, a 503's, is one of the two refusals of a registration that
// may pass of themselves: the bus-unavailable one (an error beginning busUnansweredPrefix), while
// the listener cannot write the session's record, and the consumer refusal with reason
// consumer_error (deliveryReasonConsumerError), while a consumer call failed - deliveryRefusal
// answers 503 for "a cause that may pass of itself". Every other 503 is a verdict.
func retriedRefusal(body []byte) bool {
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	return strings.HasPrefix(refusal.Error, busUnansweredPrefix) || refusal.Reason == deliveryReasonConsumerError
}

// A registration refused with either 503 that may pass of itself is tried again, and every other
// 503 is a verdict: the two answers the listener writes for those causes, and one with another
// reason (consumer_limit, a refusal until an operator raises max_consumers).
func TestRetriedRefusalTakesTheBusAndConsumerRefusalsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body  string
		retry bool
	}{
		{`{"error":"` + busUnansweredPrefix + `read ses_x's interest record: context deadline exceeded"}`, true},
		{`{"error":"the session consumer could not be created","reason":"` + deliveryReasonConsumerError + `"}`, true},
		{`{"error":"the stream holds as many consumers as it allows","reason":"` + deliveryReasonConsumerLimit + `"}`, false},
		{`not json`, false},
	} {
		if got := retriedRefusal([]byte(tc.body)); got != tc.retry {
			t.Errorf("retriedRefusal(%s) = %v, want %v", tc.body, got, tc.retry)
		}
	}
}

// awaitPulled waits until it has seen a waiting pull on each session's consumer.
// It stops reading a consumer once it has seen its pull.
func awaitPulled(t *testing.T, consumers *bus.SessionConsumers, sessionIDs []string) {
	t.Helper()
	ctx := testwait.Context(t)
	remaining := sessionIDs
	testwait.Until(t, "every session's consumer to have a pull waiting", func() (string, bool) {
		for len(remaining) > 0 {
			sessionID := remaining[0]
			info, err := consumers.Info(ctx, sessionID)
			if err != nil || info.NumWaiting == 0 {
				return fmt.Sprintf("%d without a pull (first: %s): %+v, %v", len(remaining), sessionID, info, err), false
			}
			remaining = remaining[1:]
		}
		return "every consumer has had a pull waiting", true
	})
}

// A listener killed (SIGKILL) while it relays many sessions restarts every one of their consumers
// at once when it starts again, from its watched session cache, with no new registration: each
// session, none of which ever sent a resume point, receives the messages stored while the listener
// was down once its restart has restarted the consumers, each in stream order. The restarts wait
// their turn (relayRestartLimit); this row does not show that none of their calls timed out while
// waiting, since a bus held as the forced run holds it makes restart calls time out and retry
// ("session relay could not restart the session's consumer; retrying"), and the backlog still
// arrives.
//
// Delivery here is at least once: a relay whose session answered no frame within relayReceiptWait
// pauses, then "restarts at the ack floor and sends the session its unanswered messages again"
// (relayPauseFirst, session_relay.go), and every agent host is told "Delivery is at-least-once,
// possibly out of order across topics; use id for dedupe" (packages/envoy-client/src/
// tool-contract.ts). So a second frame of an event already received counts as that event's copy,
// deduped by its event id as a session's ledger dedupes it, only where the relay says why it sent
// one: it must be the same stored message, and the restarted listener must have logged, for that
// session, a pause or a restart at the ack floor (relayCopyCauses). A copy with no such line is
// a duplicate the contract does not allow.
func TestSessionConsumerBurstOfRestartsDeliversEveryBacklog(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	uri := testnats.URL(t)
	const machineID = "relay-burst"
	const perSession = 3
	listener := startListenerProcess(t, binary, uri, machineID)
	listener.waitHealthy(t)
	consumers := observeConsumers(t, uri)
	standIn := startBurstStandIn(t, uri, burstSessions*perSession*2)
	run := id.New()
	sessionIDs := make([]string, burstSessions)
	for i := range sessionIDs {
		sessionIDs[i] = fmt.Sprintf("ses_burst_%s_%03d", run, i)
	}
	registerBurst(t, listener.port, sessionIDs)
	awaitPulled(t, consumers, sessionIDs)

	if err := listener.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the listener: %v", err)
	}
	testwait.Receive(t, "the killed listener to exit", listener.Exited)
	publisher := connectPublisher(t, uri)
	want := map[string][]string{}
	for i := range perSession {
		for _, sessionID := range sessionIDs {
			item := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), fmt.Sprintf("while the listener was down %d", i))
			if err := publisher.Publish(item); err != nil {
				t.Fatalf("publish to %s: %v", sessionID, err)
			}
			want[sessionID] = append(want[sessionID], item.EventID)
		}
	}

	restarted := startListenerProcess(t, binary, uri, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the restarted listener's output:\n%s", restarted.Output.String())
		}
	})
	got := map[string][]burstFrame{}
	seen := map[string]map[string]burstFrame{}
	copies := map[string][]burstFrame{}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, sessionID := range sessionIDs {
			if len(got[sessionID]) < perSession {
				t.Logf("%s received %d of its %d backlog frames: %+v", sessionID, len(got[sessionID]), perSession, got[sessionID])
			}
		}
	})
	take := func(frame burstFrame) (copied bool) {
		if seen[frame.sessionID] == nil {
			seen[frame.sessionID] = map[string]burstFrame{}
		}
		first, copied := seen[frame.sessionID][frame.eventID]
		if !copied {
			seen[frame.sessionID][frame.eventID] = frame
			got[frame.sessionID] = append(got[frame.sessionID], frame)
			return false
		}
		if first != frame {
			t.Fatalf("%s received event %s again as %+v, not as the message it first received, %+v", frame.sessionID, frame.eventID, frame, first)
		}
		copies[frame.sessionID] = append(copies[frame.sessionID], frame)
		return true
	}
	for missing := burstSessions * perSession; missing > 0; {
		if !take(testwait.Receive(t, "a backlog frame after the listener's restart", standIn.frames)) {
			missing--
		}
	}
	t.Logf("every session had its backlog after the listener's restart")
	// A copy that came after the last first frame is still in the channel: each one buffered is
	// read and judged as the others are, and named as late.
	for late := true; late; {
		select {
		case frame := <-standIn.frames:
			if !take(frame) {
				t.Fatalf("%s received %s, an event it was never sent, after its whole backlog", frame.sessionID, frame.eventID)
			}
			t.Logf("%s received a late copy of %s (stream sequence %d)", frame.sessionID, frame.eventID, frame.seq)
		default:
			late = false
		}
	}
	output := restarted.Output.String()
	for sessionID, sent := range copies {
		cause := relayCopyCause(output, sessionID)
		if cause == "" {
			t.Fatalf("%s received %d copies (%+v) and the restarted listener logged no pause or restart at the ack floor for it: a copy with no cause is a duplicate", sessionID, len(sent), sent)
		}
		t.Logf("%s received %d copies, at least once: the relay logged %q", sessionID, len(sent), cause)
	}
	for _, sessionID := range sessionIDs {
		frames := got[sessionID]
		events := make([]string, len(frames))
		for i, frame := range frames {
			events[i] = frame.eventID
			if i > 0 && frame.seq <= frames[i-1].seq {
				t.Fatalf("the frames of %s are out of stream order: %+v", sessionID, frames)
			}
		}
		if strings.Join(events, ",") != strings.Join(want[sessionID], ",") {
			t.Fatalf("%s received %v, want each of %v, in order", sessionID, events, want[sessionID])
		}
	}
}

// relayCopyCauses are the relay's lines that send a session its unanswered messages again: a pause
// after the receipt wait (relayPauseFirst) and a restart at the ack floor after a pull or a publish
// failed (session_relay.go).
var relayCopyCauses = []string{"session relay paused: the session answered no frame within the receipt wait", "restarting at the ack floor"}

// relayCopyCause is the first of a listener's log lines in output that names sessionID and is one
// of relayCopyCauses, as its msg, or "" when there is none.
func relayCopyCause(output, sessionID string) string {
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg       string `json:"msg"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.SessionID != sessionID {
			continue
		}
		for _, cause := range relayCopyCauses {
			if strings.Contains(record.Msg, cause) {
				return record.Msg
			}
		}
	}
	return ""
}
