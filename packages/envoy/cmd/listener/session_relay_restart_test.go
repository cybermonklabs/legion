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

var errCreateFault = errors.New("create fault injected by the test")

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

func requireNoConsumer(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	if info, err := consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s after its restart's create failed: %+v, %v; want it deleted", sessionID, info, err)
	}
}

func sessionWithAHeldFrame(t *testing.T, prefix string) (*relayRig, *clocktest.Fake, string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, prefix)
	return rig, fake, sessionID, standIn, held, floor
}

func sessionWithAHeldFrameOn(t *testing.T, rig *relayRig, prefix string) (string, *sessionStandIn, contracts.Envelope, uint64) {
	t.Helper()
	sessionID := prefix + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	var holdNext atomic.Bool
	standIn := startSessionStandIn(t, rig.url, sessionID, func(frame relayedFrame) []string {
		if holdNext.CompareAndSwap(true, false) {
			return []string{bus.RelayReplyReceived}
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
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return plantPastTheEnd(t, conn, info, deleted)
}

// leavePastTheEndOf is leavePastTheEnd for a test whose listeners run as processes of their own: it
// reads sessionID's consumer by its fixed name (bus.SessionConsumerName) through conn.
func leavePastTheEndOf(t *testing.T, conn *natsgo.Conn, sessionID string) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	name, err := bus.SessionConsumerName(sessionID)
	if err != nil {
		t.Fatalf("name the consumer of %s: %v", sessionID, err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream on the test's connection: %v", err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, name)
	if err != nil {
		t.Fatalf("read the consumer %s: %v", name, err)
	}
	return plantPastTheEnd(t, conn, consumer.CachedInfo(), func() {})
}

// plantPastTheEnd deletes the consumer info reads through conn and creates it again with its
// configuration, starting five past the stream's last sequence, with deleted run between the two.
// It returns the stream's first sequence, where a repair creates the consumer again.
func plantPastTheEnd(t *testing.T, conn *natsgo.Conn, info *jetstream.ConsumerInfo, deleted func()) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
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

func TestSessionConsumerRestartWhoseCreateFailsRecreatesTheConsumerAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, first := sessionPastTheEnd(t, "ses_create_failed_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 2)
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
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry before the next heartbeat", retry)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireConsumerStartsAt(t, rig.consumers, sessionID, first, "the stream's first sequence, where create clamps the start the repair read, not the stream's end")

	requireFrames(t, standIn.receive(t, len(backlog)), backlog...)
	rig.noneThroughMarker(t, standIn, sessionID)
}

const burstSessions = 200

type burstFrame struct {
	sessionID string
	eventID   string
	seq       uint64
}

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
		for _, reply := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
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

func retriedRefusal(body []byte) bool {
	var refusal struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return false
	}
	return strings.HasPrefix(refusal.Error, busUnansweredPrefix) || refusal.Reason == string(refusedConsumerError)
}

func TestRetriedRefusalTakesTheBusAndConsumerRefusalsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body  string
		retry bool
	}{
		{`{"error":"` + busUnansweredPrefix + `read ses_x's interest record: context deadline exceeded"}`, true},
		{`{"error":"the session consumer could not be created","reason":"` + string(refusedConsumerError) + `"}`, true},
		{`{"error":"the stream holds as many consumers as it allows","reason":"` + string(refusedConsumerLimit) + `"}`, false},
		{`not json`, false},
	} {
		if got := retriedRefusal([]byte(tc.body)); got != tc.retry {
			t.Errorf("retriedRefusal(%s) = %v, want %v", tc.body, got, tc.retry)
		}
	}
}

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

var relayCopyCauses = []string{"session relay paused: the session answered no frame within the receipt wait", "restarting at the ack floor"}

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
