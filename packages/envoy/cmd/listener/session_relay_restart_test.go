package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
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

func requireNoConsumer(t *testing.T, consumers *bus.SessionConsumers, sessionID string) {
	t.Helper()
	if info, err := consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s after its restart's create failed: %+v, %v; want it deleted", sessionID, info, err)
	}
}

func TestAListenersStopDuringARelaysRestartLeavesTheSessionItsConsumer(t *testing.T) {
	t.Parallel()
	rig, _, sessionID, _, _, floor := sessionWithAHeldFrame(t, "ses_relay_stopped_")
	stopped := make(chan struct{})
	stop := sync.OnceFunc(func() {
		go func() {
			defer close(stopped)
			rig.relays.stop(testwait.Context(t))
		}()
		<-rig.relays.ctx.Done()
	})
	rig.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		stop()
		return nil
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Receive(t, "the listener's stop to end its relays", stopped)
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil || info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the consumer after the listener's stop: %+v, %v; want it made again at %d, the message the session was not handed", info, err, floor+1)
	}
}

func TestADeregistrationDuringARelaysRestartLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	rig, _, sessionID, _, _, _ := sessionWithAHeldFrame(t, "ses_relay_deregistered_")
	reached, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var deletes atomic.Int32
	rig.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		if deletes.Add(1) == 1 {
			close(reached)
			<-release
		}
		return nil
	})
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Receive(t, "the relay's restart to delete the consumer", reached)
	rig.deregisterWithoutWaiting(t, sessionID, "")
	free()
	awaitConsumerDeletes(t, rig.deps.consumers, "the test reads the consumer")
	testwait.Returns(t, "the relay's restart to end", func() { rig.relays.stop(testwait.Context(t)) })
	rig.requireNoConsumer(t, sessionID)
}

func TestARegistrationAtAnotherListenerAfterACutRestartDeliversTheUnseenMessage(t *testing.T) {
	t.Parallel()
	ending, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_relay_cut_" + id.New()
	topic := "notifications.github.o." + id.New() + ".push"
	var answered atomic.Bool
	standIn := startSessionStandIn(t, ending.url, sessionID, func(frame relayedFrame) []string {
		if answered.CompareAndSwap(false, true) {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	first := ending.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	if first.Delivery == nil || first.Delivery.ConsumerStart == 0 {
		t.Fatalf("the first registration answered %s, want its consumer's start", first.raw)
	}
	unseen, _ := ending.storeEvent(t, topic)
	requireFrames(t, standIn.receive(t, 1), unseen)
	awaitAckState(t, ending.consumers, sessionID, 1, first.Delivery.ConsumerStart-1)
	awaitSessionConsumerStored(t, ending.harness.client.Conn, sessionID)

	failed := failCreates(t, ending, sessionID, 1)
	ending.subscribe(t, consumerRegistration(sessionID, "epoch-2", topic))
	awaitCreateFailure(t, failed)
	testwait.Returns(t, "the first listener's relays to stop", func() { ending.relays.stop(testwait.Context(t)) })
	requireNoConsumer(t, ending.consumers, sessionID)
	later, _ := ending.storeEvent(t, topic)

	next := newRelayRigUnownedOn(t, relayRigClient(t, ending.url), ending.url, relayPauseFirst, relayPauseMax)
	next.relays.setOwned(true)
	answer := next.subscribe(t, consumerRegistration(sessionID, "epoch-3", topic))
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != first.Delivery.ConsumerStart {
		t.Fatalf("the registration at the next listener answered %s, want its consumer to start at %d, at or below the message the session was not handed", answer.raw, first.Delivery.ConsumerStart)
	}
	requireFrames(t, standIn.receive(t, 2), unseen, later)
}

func TestAListenerGivesItsStoreOfSavedStartsTheStreamsCopies(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cfg := config.Service{MachineID: "saved-starts", NATSURLs: cluster.URLs(), NATSReplicas: 3}
	start := newNATSStart(listenerCredentialWait)
	start.extra = append(start.extra, append(heldClient(t), bus.WithEnvironment(testnats.SeedOnly("")))...)
	client, err := connectListenerBus(cfg, nil, listenerTryInstance, start)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	delivery, err := startSessionDelivery(cfg, bus.SessionConsumerInactiveThreshold, client, logging.NewWithWriter("test", io.Discard), nil, start)
	if err != nil {
		t.Fatalf("connect the listener's session consumers: %v", err)
	}
	t.Cleanup(delivery.close)
	const session = "ses_store_copies"
	ctx, filters := testwait.Context(t), []string{contracts.LegacyAgentSubject(session)}
	made, err := delivery.consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("make a session's consumer: %v", err)
	}
	testnats.AwaitConsumerCopies(t, client.JS(), bus.Stream, made.Name, 3)
	if _, err := client.JS().Publish(filters[0], []byte("waiting")); err != nil {
		t.Fatalf("store the session's message: %v", err)
	}
	pull, err := delivery.consumers.Pull(ctx, session, made.Name)
	if err != nil {
		t.Fatalf("pull the session's message: %v", err)
	}
	if _, err := pull.Next(ctx); err != nil {
		t.Fatalf("read the session's message: %v", err)
	}
	pull.Stop()
	for restarted := false; !restarted; {
		try, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := delivery.consumers.RestartAtFloor(try, session, filters)
		unanswered := try.Err() != nil
		cancel()
		if restarted = err == nil; !restarted && (!unanswered || ctx.Err() != nil) {
			t.Fatalf("restart the session's consumer, the listener's first save: %v", err)
		}
	}
	settings := func(stream string) natsgo.StreamConfig {
		t.Helper()
		info, err := client.JS().StreamInfo(stream)
		if err != nil {
			t.Fatalf("read the settings of %s: %v", stream, err)
		}
		return info.Config
	}
	copies, kept := settings(bus.Stream).Replicas, settings("KV_"+bus.ConsumerRepairsBucket)
	if copies != 3 {
		t.Fatalf("control: the notification stream has %d copies, want 3", copies)
	}
	if kept.MaxAge != 72*time.Hour || kept.MaxMsgsPerSubject != 1 || kept.Replicas != copies || kept.Storage != natsgo.FileStorage || !kept.AllowMsgTTL {
		t.Fatalf("the store keeps %d values for each key for %s, in %d copies on %v, with lives of their own %t; want 1 for 72h in %d copies on disk, with lives of their own",
			kept.MaxMsgsPerSubject, kept.MaxAge, kept.Replicas, kept.Storage, kept.AllowMsgTTL, copies)
	}
}

func TestARefusedStoreOfSavedStartsRefusesNoRegistration(t *testing.T) {
	t.Parallel()
	var denied []string
	for _, subject := range natsgrant.ConsumerRepairs() {
		denied = append(denied, strconv.Quote(subject))
	}
	_, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener }
    { user: refused, password: refused, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } }
  ]
}
`, strings.Join(denied, ", ")), []string{"-js"}, false)
	url := asUser(t, uri, "listener")
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, asUser(t, uri, "refused"), nil, nil),
		url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.setOwned(true)
	sessionID, standIn, held, _ := sessionWithAHeldFrameOn(t, rig, "ses_refused_store_")
	before := rig.sessionConsumer(t, sessionID).Created
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, standIn.receive(t, 1), held)
	if after := rig.sessionConsumer(t, sessionID).Created; after.Equal(before) {
		t.Fatalf("control: the consumer is still the one of %v, want it made again by a restart", before)
	}
	rig.subscribe(t, consumerRegistration("ses_refused_other_"+id.New(), "epoch-1"))
	if rig.deps.consumers.grantRefused() {
		t.Error("the listener takes the refusal of the store for one of the session consumers, and refuses each registration for ten minutes")
	}
	if lines := strings.Count(rig.harness.logs.String(), "the store of saved starts is"); lines != 1 {
		t.Errorf("the listener logged %d lines on the store, want one:\n%s", lines, rig.harness.logs.String())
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
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	return sessionID, standIn, held, floor
}

func TestSessionConsumerRestartWhoseCreateFailsRecreatesTheConsumerAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_create_failed_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 2)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	missed := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		missed = append(missed, item)
	}
	first := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry after the failed create", first)
	fake.Set(first)
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	second := first.Add(2 * relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's second retry after the failed create", second)
	fake.Set(second)

	requireFrames(t, standIn.receive(t, len(missed)), missed...)
	rig.noneThroughMarker(t, standIn, sessionID)
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the relay created again: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the relay created the consumer again at %d, want the floor's next sequence %d", info.Config.OptStartSeq, floor+1)
	}
}

func TestSessionConsumerRegistrationWhileARestartLeftNoConsumerCreatesItAtTheFloor(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_registered_in_gap_")
	agent := contracts.LegacyAgentSubject(sessionID)

	failed := failCreates(t, rig, sessionID, 1)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	requireNoConsumer(t, rig.consumers, sessionID)
	backlog := []contracts.Envelope{held}
	for range 3 {
		item, _ := rig.storeEvent(t, agent)
		backlog = append(backlog, item)
	}
	retry := fake.Now().Add(relayRetryFirst)
	fake.AwaitArmedAt(t, "the relay's first retry before the next heartbeat", retry)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer the registration created: %v", err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the registration created the consumer at %d, want the floor's next sequence %d, not the stream's end", info.Config.OptStartSeq, floor+1)
	}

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
