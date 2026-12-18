package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role lane's forwarder publishes each holder's forwards in the order the handler handed them
// over and never waits for one forward's outcome before publishing the next: while every wait for
// one holder's forwards is held, that holder's later forwards are still published, in order, and
// another holder's forwards are published and settled.
//
// A forward counts as outstanding until its outcome is reported (roleForwarder.finish), so that
// gauge is what the test waits on. The live holder's wait counts itself settled and is then held
// too, which puts the settle counter at its number while all 100 forwards are still outstanding -
// the window a read of the settle counter took for the gauge - and the test alone ends it.
func TestRoleLaneForwarderPublishesEachHoldersForwardsInOrderWithoutWaitingForOutcomes(t *testing.T) {
	t.Parallel()
	const perHolder = 50
	harness := newListenerDeliveryHarness(t)
	silent, live := contracts.LegacyAgentSubject("ses_forwarder_silent"), contracts.LegacyAgentSubject("ses_forwarder_live")
	release, settling := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	published := map[string][]string{}
	var settled atomic.Int32
	cfg := harness.config
	cfg.forwardRole = func(subject string, item contracts.Envelope, _ string, _ time.Duration, _ bus.Keep) (func() (bus.StoredAck, error), error) {
		mu.Lock()
		published[subject] = append(published[subject], item.EventID)
		mu.Unlock()
		if subject == silent {
			return func() (bus.StoredAck, error) { <-release; return bus.StoredAck{}, bus.ErrForwardNotStored }, nil
		}
		return func() (bus.StoredAck, error) { settled.Add(1); <-settling; return bus.StoredAck{}, nil }, nil
	}
	forwarder := newRoleForwarder(cfg)
	closeOnce := func(held chan struct{}) {
		select {
		case <-held:
		default:
			close(held)
		}
	}
	t.Cleanup(func() { closeOnce(settling); closeOnce(release) })

	handed := map[string][]string{}
	for i := range perHolder {
		for _, sessionID := range []string{"ses_forwarder_silent", "ses_forwarder_live"} {
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+"forwarder-"+sessionID, fmt.Sprintf("forwarder-%s-%d", sessionID, i))
			handed[contracts.LegacyAgentSubject(sessionID)] = append(handed[contracts.LegacyAgentSubject(sessionID)], item.EventID)
			forwarder.enqueue(roleForward{item: item, sessionID: sessionID})
		}
	}
	testwait.Until(t, "every forward published and the live holder's waits counted", func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		silentPublished, livePublished, liveSettled := len(published[silent]), len(published[live]), settled.Load()
		return fmt.Sprintf("%d forwards published to the silent holder, %d to the live one, %d of the live one's waits counted", silentPublished, livePublished, liveSettled),
			silentPublished == perHolder && livePublished == perHolder && liveSettled == perHolder
	})
	mu.Lock()
	for _, subject := range []string{silent, live} {
		if !slices.Equal(published[subject], handed[subject]) {
			mu.Unlock()
			t.Fatalf("forwards to %s published in the order %v, want the order handed over %v", subject, published[subject], handed[subject])
		}
	}
	mu.Unlock()
	if outstanding := forwarder.outstanding(); outstanding != 2*perHolder {
		t.Fatalf("%d forwards outstanding while every holder's wait is held, want the %d handed over", outstanding, 2*perHolder)
	}

	// The live holder's waits are let go: each is reported as it ends, and the gauge - the one
	// number that says so - comes down to the silent holder's forwards, which the lane still holds.
	close(settling)
	testwait.Until(t, fmt.Sprintf("the live holder's %d forwards reported", perHolder), func() (int, bool) {
		outstanding := forwarder.outstanding()
		return outstanding, outstanding == perHolder
	})

	close(release)
	forwarder.settled(t)
	if logs := harness.logs.String(); strings.Count(logs, `"msg":"listener role forward failed"`) != perHolder || strings.Count(logs, `"msg":"listener role forwarded"`) != perHolder {
		t.Fatalf("the forwarder reported %d failed forwards and %d delivered, want %d of each:\n%s",
			strings.Count(logs, `"msg":"listener role forward failed"`), strings.Count(logs, `"msg":"listener role forwarded"`), perHolder, logs)
	}
}

// startRoleLaneListeners starts one listener binary per machine id against uri, with env added to
// each one's environment, and waits until every one is healthy. Each one's output is logged when the
// test fails.
func startRoleLaneListeners(t *testing.T, uri string, env []string, machineIDs ...string) []*listenerProcess {
	t.Helper()
	binary := cmdtest.Build(t, "envoy-listener")
	listeners := make([]*listenerProcess, len(machineIDs))
	for i, machineID := range machineIDs {
		listeners[i] = startListenerProcess(t, binary, uri, machineID, env...)
	}
	t.Cleanup(func() {
		if t.Failed() {
			for i, listener := range listeners {
				t.Logf("listener %s:\n%s", machineIDs[i], listener.Output.String())
			}
		}
	})
	for _, listener := range listeners {
		listener.waitHealthy(t)
	}
	return listeners
}

// claimRoleThrough registers a session as Oh My Pi does, asking for the consumer its messages are
// relayed from, through listener, has it claim role, and returns its id. Each post is sent again
// while the listener answers it a 5xx or a 408, as a deployed client sends such an answer's request
// again (mayHaveReachedServer, packages/contracts/src/http-status.ts, read by envoy-client's
// transport.ts). The listener keeps production's bounds, and on a loaded runner one try spent
// one of them before its bus work was done: in CI the known-session record write's own 1 s
// (knownRecordWriteBound), and the row failed at its setup with "/v1/interests/subscribe: status
// 503 … the message bus did not answer: … context deadline exceeded". A slow bus can end a try in
// other 503s too: a session consumer call past the registration's budget is answered
// consumer_error, and a principal check past its bound ErrPrincipalUnrecorded. Both posts write
// again what a first post that landed wrote: the registration is the session's heartbeat
// (holderRegistration), and the claim is the same session's.
func claimRoleThrough(t *testing.T, listener *listenerProcess, role string) string {
	t.Helper()
	sessionID := "ses_role_lane_" + id.New()
	postAsAClient(t, listener, "/v1/interests/subscribe", holderRegistration(sessionID))
	postAsAClient(t, listener, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"`+role+`"}`)
	return sessionID
}

// postAsAClient posts body to listener's path as the test's shared-token caller until the
// listener answers 200, sending it again while the answer is one a deployed client sends again
// (sentAgainByAClient), within the test's bound, which names the last answer, and fails t at once
// on any other answer.
func postAsAClient(t *testing.T, listener *listenerProcess, path, body string) {
	t.Helper()
	testwait.Until(t, "the listener on port "+strconv.Itoa(listener.port)+" to answer "+path+" 200", func() (string, bool) {
		status, answer := callListener(t, listener.port, http.MethodPost, path, body)
		if status == http.StatusOK {
			return "", true
		}
		if !sentAgainByAClient(status) {
			t.Fatalf("%s: status %d: %s", path, status, answer)
		}
		return fmt.Sprintf("status %d: %s", status, answer), false
	})
}

// sentAgainByAClient reports whether a deployed client sends again a request the listener answered
// with status: a 5xx or a 408, after which the request may have reached the server
// (mayHaveReachedServer, packages/contracts/src/http-status.ts).
func sentAgainByAClient(status int) bool {
	return status >= http.StatusInternalServerError || status == http.StatusRequestTimeout
}

// holderRegistration is the registration body a role lane holder posts to
// /v1/interests/subscribe: at its first registration (claimRoleThrough) and at each renewal
// (keepRegistered). It is one body at one consumer epoch, so a renewal is a heartbeat of the
// session the first registration made, as a plugin's is, and never a client that connected anew.
func holderRegistration(sessionID string) string {
	return consumerRegistration(sessionID, "epoch-1")
}

// keepRegistered keeps sessionID, registered through listener, live there until the test ends:
// it posts the session's registration again every session.LiveWindow/10 on a goroutine of its
// own, and returns at once. A row whose holder is judged in a listener process needs it, because
// that process's session registry judges the holder by the age of its last registration on the
// process's own clock (session.StateOf), which no clock of the test reaches: a holder registered
// once reads unresponsive session.LiveWindow later, and the role lane then keeps its messages
// rather than forward them. A real session registers again at every heartbeat
// (SESSION_HEARTBEAT_MS), and so does the row, so no verdict depends on how long the row takes.
// The interval decides nothing: a row that ends within it renews nothing, and a row that runs
// past it stays live. The ticker runs on the real clock on purpose, since the process judges the
// holder on the real clock, and it is the one real-clock interval such a row adds.
//
// A renewal posts the very registration claimRoleThrough posted (holderRegistration) to
// POST /v1/interests/subscribe, the route a plugin's heartbeat posts (subscribeHandler). For a
// session that is live it moves the session entry's last registration (UpdatedAt) and renews the
// role claim the session holds, and nothing else the row reads: the topics it registers are merged
// into the stored row (store.MergedTopics), so the role's lane stays in it; its epoch is the
// entry's, so the consumer is updated in place and its relay is not restarted
// (registeredSession.epochChanged); and a heartbeat of a live session hands over no kept lane
// (registeredSession.returning).
//
// The test's cleanup stops the loop and waits for it to return, so no renewal outlives the test.
// A caller calls it once the listeners have started, so that cleanup runs before theirs (cleanups
// run last in, first out) and no renewal is posted to a listener being stopped. A renewal that
// fails is reported with t.Errorf, naming the session and the error, unless the cleanup has
// stopped the loop, which is then what ended the renewal's request. A renewal answered with what a
// deployed client sends again (sentAgainByAClient) is a missed heartbeat, not a failure: such a
// client registers again, and so does the loop at its next tick, and a renewal that lands within
// session.LiveWindow keeps the holder live.
func keepRegistered(t *testing.T, listener *listenerProcess, sessionID string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(session.LiveWindow / 10)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if err := renewRegistration(ctx, listener, sessionID); err != nil && ctx.Err() == nil {
				t.Errorf("renew %s's registration through the listener on port %d: %v", sessionID, listener.port, err)
			}
		}
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the end of "+sessionID+"'s renewals", done)
	})
}

// renewRegistration posts sessionID's registration (holderRegistration) to listener's
// /v1/interests/subscribe once, as the test's shared-token caller, and returns why it was not
// answered 200. ctx is the request's, which keepRegistered's cleanup cancels.
func renewRegistration(ctx context.Context, listener *listenerProcess, sessionID string) error {
	url := "http://127.0.0.1:" + strconv.Itoa(listener.port) + "/v1/interests/subscribe"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(holderRegistration(sessionID)))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	if response.StatusCode != http.StatusOK && !sentAgainByAClient(response.StatusCode) {
		return fmt.Errorf("status %d: %s", response.StatusCode, answer)
	}
	return nil
}

// The role lane holder's renewal counts an answer a deployed client sends again (a 5xx or a 408)
// as a missed heartbeat and any other answer but 200 as a failure, against a listener stand-in that
// gives each answer.
func TestARoleLaneRenewalCountsWhatAClientSendsAgainAsAMissedHeartbeat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		failed bool
	}{
		{http.StatusOK, false},
		{http.StatusServiceUnavailable, false},
		{http.StatusInternalServerError, false},
		{http.StatusRequestTimeout, false},
		{http.StatusBadRequest, true},
		{http.StatusConflict, true},
		{http.StatusTooManyRequests, true},
	} {
		t.Run(strconv.Itoa(row.status), func(t *testing.T) {
			t.Parallel()
			stand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, `{"error":"the stand-in's answer"}`)
			}))
			t.Cleanup(stand.Close)
			port, err := strconv.Atoi(stand.URL[strings.LastIndex(stand.URL, ":")+1:])
			if err != nil {
				t.Fatalf("read the stand-in's port from %s: %v", stand.URL, err)
			}
			err = renewRegistration(testwait.Context(t), &listenerProcess{port: port}, "ses_role_lane_renewal")
			if (err != nil) != row.failed {
				t.Fatalf("a renewal answered %d returned %v, want a failure: %t", row.status, err, row.failed)
			}
		})
	}
}

// roleLaneFrame is a forward a holder stand-in received, with the time it arrived.
type roleLaneFrame struct {
	item    contracts.Envelope
	arrived time.Time
}

// receiveRoleForwards stands in for sessionID's agent pump on conn: it hands every forward it
// receives to the returned channel, with its arrival time, and answers nothing, as a session
// answers no forward (startRoleForward).
func receiveRoleForwards(t *testing.T, conn *natsgo.Conn, sessionID string) <-chan roleLaneFrame {
	t.Helper()
	frames := make(chan roleLaneFrame, 1024)
	subscription, err := conn.Subscribe(contracts.LegacyAgentSubject(sessionID), func(msg *natsgo.Msg) {
		arrived := time.Now()
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Errorf("decode a forward to %s: %v", sessionID, err)
			return
		}
		frames <- roleLaneFrame{item: item, arrived: arrived}
	})
	if err != nil {
		t.Fatalf("subscribe as %s: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription as %s: %v", sessionID, err)
	}
	return frames
}

// publishRoleMessage publishes a new role message on role's lane over core NATS, as a session on its
// own connection does, and returns it.
func publishRoleMessage(t *testing.T, conn *natsgo.Conn, role, message string) contracts.Envelope {
	t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal a role message: %v", err)
	}
	if err := conn.Publish(item.Topic, data); err != nil {
		t.Fatalf("publish a role message on %s: %v", item.Topic, err)
	}
	return item
}

// gatherForwards returns the first n forwards the holder receives, each read through the shared
// wait. It ends on the count: a caller proves that no forward comes past them from what the
// listeners report once they have settled (settledRoleForwards), never from a window of quiet.
func gatherForwards(t *testing.T, frames <-chan roleLaneFrame, n int) []roleLaneFrame {
	t.Helper()
	got := make([]roleLaneFrame, 0, n)
	for len(got) < n {
		got = append(got, testwait.Receive(t, fmt.Sprintf("forward %d of the %d the holder is sent, after %d", len(got)+1, n, len(got)), frames))
	}
	return got
}

// noForwardPast fails when the holder has been handed a forward past the n its caller read. The
// caller calls it once the listeners have settled and logged one forward for each message, so it
// reads what has already come and holds no window.
func noForwardPast(t *testing.T, frames <-chan roleLaneFrame, n int) {
	t.Helper()
	select {
	case frame := <-frames:
		t.Fatalf("the holder received forward %d, of event %s, past the %d the listeners forwarded", n+1, frame.item.EventID, n)
	default:
	}
}

// requireOncePerMessage fails the test unless frames carry each of published exactly once, each as
// its role forward.
func requireOncePerMessage(t *testing.T, frames []roleLaneFrame, published []contracts.Envelope) {
	t.Helper()
	want := map[string]bool{}
	for _, item := range published {
		want[item.EventID] = true
	}
	seen := map[string]int{}
	for _, frame := range frames {
		if !want[frame.item.EventID] || frame.item.DedupeKey != roleForwardDedupePrefix+"live-topics-test."+frame.item.EventID {
			t.Fatalf("the holder received event %s dedupe key %q, not the role forward of a published message", frame.item.EventID, frame.item.DedupeKey)
		}
		seen[frame.item.EventID]++
	}
	for event, count := range seen {
		if count != 1 {
			t.Fatalf("the holder received event %s %d times, want once", event, count)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("the holder received %d of the %d published messages", len(seen), len(want))
	}
}

// requireRoleLaneQueue fails unless listener, which runs as machine, subscribed its role lane once,
// in queue group queue. The group decides which listeners NATS hands each role message to: one
// listener of all those in the shared group (bus.RoleLaneQueue), and every listener in its own
// machine's group (bus.ListenerQueue). So it is what a count of the role messages the listeners
// take stands on (settledRoleForwards): a listener in another group would be handed messages that
// count does not expect.
func requireRoleLaneQueue(t *testing.T, listener *listenerProcess, machine, queue string) {
	t.Helper()
	subscribed := countRecords(listener, "role lane subscribed", func(map[string]any) bool { return true })
	inQueue := countRecords(listener, "role lane subscribed", func(record map[string]any) bool { return record["queue"] == queue })
	if subscribed != 1 || inQueue != 1 {
		t.Fatalf("listener %s subscribed its role lane %d times, %d of them in the queue group %s; want once, in that group:\n%s",
			machine, subscribed, inQueue, queue, listener.Output.String())
	}
}

// roleLaneTally is what listeners logged of one role's messages: how many they took from their
// lanes ("listener received"), and the outcomes of the forwards those made, delivered ("listener
// role forwarded") and failed ("listener role forward failed").
type roleLaneTally struct {
	received, forwarded, failed int
}

func (r roleLaneTally) String() string {
	return fmt.Sprintf("%d role messages taken, %d forwards delivered, %d failed", r.received, r.forwarded, r.failed)
}

// roleLaneLogged is what listener logged of role's messages, counted in one pass over its output.
func roleLaneLogged(listener *listenerProcess, role string) roleLaneTally {
	topic := contracts.RoleTopicPrefix + role
	var tally roleLaneTally
	for line := range strings.SplitSeq(listener.Output.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["topic"] != topic {
			continue
		}
		switch record["msg"] {
		case "listener received":
			tally.received++
		case "listener role forwarded":
			tally.forwarded++
		case "listener role forward failed":
			tally.failed++
		}
	}
	return tally
}

// settledRoleForwards waits, through the shared wait, until the listeners have taken at least
// received role messages of role from their lanes in all and every forward those messages made has
// its outcome: each listener logged an outcome for each message of role it took, and its /metrics,
// read after its log, counts no role forward outstanding (envoy_role_forwards_outstanding). It
// returns what the listeners logged of role then.
//
// A listener logs each message it takes before its handler hands the message's forward over, and
// each forward's outcome before the forwarder frees the forward's slot, which the gauge counts. So
// a listener whose log holds an outcome for each message it took, and whose gauge then reads 0, has
// reported every forward of those messages: a message forwarded twice holds the second forward's
// slot until that outcome is logged too, and then shows as more outcomes than messages. A message
// still in a lane's buffer is none the listeners took; the caller knows how many their lanes are
// handed from the queue group each subscribed in (requireRoleLaneQueue), and passes that as
// received.
func settledRoleForwards(t *testing.T, role string, received int, listeners ...*listenerProcess) roleLaneTally {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, fmt.Sprintf("the listeners to take %d role messages of %s and log the outcome of each one's forward, with no forward outstanding", received, role), func() (roleLaneTally, bool) {
		var total roleLaneTally
		settled := true
		for _, listener := range listeners {
			logged := roleLaneLogged(listener, role)
			total.received += logged.received
			total.forwarded += logged.forwarded
			total.failed += logged.failed
			if logged.forwarded+logged.failed < logged.received || metricValue(ctx, t, listener, "envoy_role_forwards_outstanding") != 0 {
				settled = false
			}
		}
		return total, settled && total.received >= received
	})
}

// storedForwards counts the messages the notification stream holds on subject.
func storedForwards(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

// metricValue reads, within ctx, the value the listener's /metrics reports for the unlabelled
// metric name.
func metricValue(ctx context.Context, t *testing.T, listener *listenerProcess, name string) int64 {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/metrics", nil)
	if err != nil {
		t.Fatalf("build the /metrics request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("scrape /metrics: %v", err)
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if value, ok := strings.CutPrefix(scanner.Text(), name+" "); ok {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("metric %s = %q: %v", name, value, err)
			}
			return parsed
		}
	}
	t.Fatalf("/metrics reports no %s", name)
	return 0
}

// Two listeners share the role lane's queue group, so each role message is forwarded by one of
// them: the holder receives each of 100 role messages once, the stream stores one forward per
// message on the holder's agent subject, and the two listeners took 100 messages from their lanes
// and forwarded 100 in all. In machine groups each listener forwards every message, 200 in all,
// and the holder receives each twice.
//
// That no forward comes past the 100 is read from what the listeners report, not from a window of
// quiet: each subscribed its lane once, in the shared group, in which NATS hands each message to
// one of them, and once settled they took 100 messages and logged one forward for each.
func TestRoleLaneForwardsAndStoresEachRoleMessageOnceAcrossTwoListeners(t *testing.T) {
	t.Parallel()
	const messages = 100
	uri := testnats.URL(t)
	machines := []string{"role-lane-once-a", "role-lane-once-b"}
	listeners := startRoleLaneListeners(t, uri, nil, machines...)
	for i, listener := range listeners {
		requireRoleLaneQueue(t, listener, machines[i], bus.RoleLaneQueue)
	}
	role := "role-lane-once-" + id.New()
	holderID := claimRoleThrough(t, listeners[0], role)
	keepRegistered(t, listeners[0], holderID)
	client := connectPublisher(t, uri)
	holderFrames := receiveRoleForwards(t, client.Conn, holderID)

	published := make([]contracts.Envelope, 0, messages)
	for i := range messages {
		published = append(published, publishRoleMessage(t, client.Conn, role, "role lane message "+strconv.Itoa(i)))
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	frames := gatherForwards(t, holderFrames, messages)
	tally := settledRoleForwards(t, role, messages, listeners...)
	stored := storedForwards(t, client, contracts.LegacyAgentSubject(holderID))
	t.Logf("%d role messages: the holder received %d forwards, the listeners logged %s, the stream stores %d", messages, len(frames), tally, stored)
	if tally.received != messages || tally.forwarded != messages || tally.failed != 0 || stored != messages {
		t.Fatalf("%d role messages: the listeners logged %s, the stream stores %d; want %d taken, forwarded and stored, none failed", messages, tally, stored, messages)
	}
	requireOncePerMessage(t, frames, published)
	noForwardPast(t, holderFrames, messages)
}

// The role lane forwards off its handler, so one role's messages do not wait behind another's:
// across two listeners, the busier of two roles takes 40 messages a second for 10 s while the
// other takes one for every four of them, and each of the busier role's messages reaches its
// holder within 1 s of its publish at the 99th percentile. The role lane queues what it has not
// handled rather than dropping it, so every message arrives and neither listener reports a slow
// consumer. A handler that forwarded inline, waiting for the stream's acknowledgement of each
// message before reading the next, stalls behind every one.
//
// The load is 400 messages over 10 s. A forward slow enough that the two listeners together fall
// behind the rate builds a backlog that grows with the load's length: over 10 s it pushes the 99th
// percentile past 1 s, where over a quarter of that, 100 messages in 2.5 s, it does not. The
// gathering ends on the count, and that no forward comes past them is read from what the listeners
// report once settled, as the row of each message once across two listeners reads it.
func TestRoleLaneForwardsOneRoleWithoutDelayingAnother(t *testing.T) {
	// Not parallel: it requires the busier role's forwards to reach their holder within 1 s of
	// their publish at the 99th percentile.
	const (
		rate     = 40
		duration = 10 * time.Second
		messages = rate * int(duration/time.Second)
	)
	uri := testnats.URL(t)
	machines := []string{"role-lane-busy-a", "role-lane-busy-b"}
	listeners := startRoleLaneListeners(t, uri, nil, machines...)
	for i, listener := range listeners {
		requireRoleLaneQueue(t, listener, machines[i], bus.RoleLaneQueue)
	}
	otherRole, liveRole := "role-lane-other-"+id.New(), "role-lane-live-"+id.New()
	otherID := claimRoleThrough(t, listeners[0], otherRole)
	keepRegistered(t, listeners[0], otherID)
	liveID := claimRoleThrough(t, listeners[1], liveRole)
	keepRegistered(t, listeners[1], liveID)
	holders := connectPublisher(t, uri)
	otherFrames := receiveRoleForwards(t, holders.Conn, otherID)
	liveFrames := receiveRoleForwards(t, holders.Conn, liveID)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)

	publishedAt := map[string]time.Time{}
	published := make([]contracts.Envelope, 0, messages)
	ticker := time.NewTicker(time.Second / rate)
	for i := range messages {
		<-ticker.C
		if i%4 == 0 {
			publishRoleMessage(t, publisher, otherRole, "for the other holder "+strconv.Itoa(i))
		}
		item := newEnvelope("agent", contracts.RoleTopicPrefix+liveRole, "for the live holder "+strconv.Itoa(i))
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal a role message: %v", err)
		}
		publishedAt[item.EventID] = time.Now()
		if err := publisher.Publish(item.Topic, data); err != nil {
			t.Fatalf("publish a role message: %v", err)
		}
		published = append(published, item)
	}
	ticker.Stop()

	frames := gatherForwards(t, liveFrames, messages)
	latencies := make([]time.Duration, 0, messages)
	for _, frame := range frames {
		latencies = append(latencies, frame.arrived.Sub(publishedAt[frame.item.EventID]))
	}
	slices.Sort(latencies)
	p50 := latencies[len(latencies)/2]
	p99 := latencies[int(math.Ceil(0.99*float64(len(latencies))))-1]
	t.Logf("%d messages: forward latency p50 %s, p99 %s, slowest %s", messages, p50, p99, latencies[len(latencies)-1])
	if p99 >= time.Second {
		t.Fatalf("forward p99 %s while another role took its own messages, want under 1 s", p99)
	}
	requireOncePerMessage(t, frames, published)
	testwait.Receive(t, "a forward to the other role's holder, without which the row proves nothing about two roles at once", otherFrames)
	tally := settledRoleForwards(t, liveRole, messages, listeners...)
	if tally.received != messages || tally.forwarded != messages || tally.failed != 0 {
		t.Fatalf("the listeners logged %s of the busier role, want %d taken and forwarded, none failed", tally, messages)
	}
	noForwardPast(t, liveFrames, messages)
	ctx := testwait.Context(t)
	for i, listener := range listeners {
		if slow := metricValue(ctx, t, listener, "envoy_role_lane_slow_consumers"); slow != 0 {
			t.Fatalf("listener %d reports %d slow-consumer errors on its role lane, want 0", i, slow)
		}
		if countRecords(listener, "role lane slow consumers", func(map[string]any) bool { return true }) != 0 {
			t.Fatalf("listener %d logged a role lane slow consumer:\n%s", i, listener.Output.String())
		}
	}
}

// On a hub whose grant predates the shared queue group, each listener subscribes the role lane in
// its machine's group, so each of two listeners on two machine ids forwards every role message:
// the holder receives each live twice, and the stream still stores one forward per message, since
// each forward carries the message's event id and the holder's subject as its Nats-Msg-Id (its
// dedupe key is the sender's choice, so roleForward.msgID names it by its event id).
//
// The publisher takes the user's seed through bus.WithEnvironment and each listener through its
// own environment, so the test sets nothing of the process's own. That no forward comes past the
// 40 is read from what the listeners report: each subscribed its lane once, in its machine's group,
// in which NATS hands it every message, and once settled they took 40 messages and logged one
// forward for each.
func TestRoleLaneRefusedSharedQueueFallsBackToMachineGroupsAndStoresOneCopy(t *testing.T) {
	t.Parallel()
	const messages = 20
	machines := []string{"role-lane-grant-a", "role-lane-grant-b"}
	seed, public := testnats.User(t)
	allow := []string{"_INBOX.>", contracts.AgentTopicPrefix + ">"}
	for _, machine := range machines {
		allow = append(allow, contracts.RoleTopicPrefix+"> "+bus.ListenerQueue(machine))
	}
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, allow...), []string{"-js"}, false)
	listeners := startRoleLaneListeners(t, uri, []string{"NATS_NKEY_SEED=" + seed}, machines...)
	for i, listener := range listeners {
		requireRoleLaneQueue(t, listener, machines[i], bus.ListenerQueue(machines[i]))
	}
	role := "role-lane-grant-" + id.New()
	holderID := claimRoleThrough(t, listeners[0], role)
	keepRegistered(t, listeners[0], holderID)
	client, err := bus.Connect([]string{uri}, bus.WithName("listener-test-publisher"), bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(client.Close)
	frames := receiveRoleForwards(t, client.Conn, holderID)

	published := make([]contracts.Envelope, 0, messages)
	for i := range messages {
		published = append(published, publishRoleMessage(t, client.Conn, role, "machine group message "+strconv.Itoa(i)))
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	received := gatherForwards(t, frames, 2*messages)
	perEvent := map[string]int{}
	for _, frame := range received {
		perEvent[frame.item.EventID]++
	}
	for _, item := range published {
		if perEvent[item.EventID] != 2 {
			t.Fatalf("the holder received event %s %d times live, want once from each listener (%d forwards for %d messages)", item.EventID, perEvent[item.EventID], len(received), messages)
		}
	}
	if tally := settledRoleForwards(t, role, 2*messages, listeners...); tally.received != 2*messages || tally.forwarded != 2*messages || tally.failed != 0 {
		t.Fatalf("the listeners logged %s, want %d taken and forwarded, every message by each, none failed", tally, 2*messages)
	}
	noForwardPast(t, frames, 2*messages)
	if stored := storedForwards(t, client, contracts.LegacyAgentSubject(holderID)); stored != messages {
		t.Fatalf("the stream stores %d forwards on the holder's agent subject, want one per message, %d", stored, messages)
	}
}

// A forward the stream does not store is not delivered, though its holder received it live: with
// the stream narrowed so that it captures no agent subject, no acknowledgement comes back within
// the forward's window, and the listener reports the role message delivery_failed.
//
// The row runs the listener binary (startRoleLaneListeners), so what it proves is the binary's own
// wiring of the role lane: main.go gives the delivery configuration the forward over the
// listener's client (forwardRole: startRoleForward(client, clock.Real())), wires the role forwarder over that
// configuration (wireRoleForwarder) and subscribes the role lane with its handler (startRoleLane,
// coreNATSDeliveryHandler). A forward that does not wait for the stream to store it, or a wait
// that reads a forward the stream did not store as stored, is logged delivered, and the row fails.
//
// The row narrows the agent subjects once, before the claim, as a hub move's quiesce narrows them
// (bustest.NarrowStream): notifications.agent.> becomes notifications.agent.__envoy_move_frozen.>,
// and the stream is stamped with a generation above every build's. The binary's stream keeper
// leaves a stream of a higher generation as it is, and would put none of the binary's own subjects
// back anyway, since the binary's notifications.agent.> overlaps the narrowed subject
// (bus.keptSubjects). So from the narrowing to the row's end the stream captures no holder's agent
// subject and stores no copy of the forward: no acknowledgement of a stored copy can come, and the
// forward's window is how the forward ends. The stream is the row's own (testnats.URL gives each
// test a JetStream account of its own, whose streams it deletes when the test ends), so the row
// leaves it narrowed.
//
// The forward's window is production's, roleForwardTimeout (2 s), which the binary hands each
// forward and the row does not shorten: a budget for one call, and no wait of the row's. The
// listener's session registry judges the holder by the age of its last registration on the
// process's own clock, which no clock of the test reaches, so the row renews the holder's
// registration from its claim to the row's end (keepRegistered), as a session's heartbeat does,
// and the holder stays live however long the row takes. Every wait is the shared wait's: for the
// forward the holder receives; for the listener to log the outcome of the forward of the message
// it took, with no forward outstanding (settledRoleForwards), after which no other outcome can
// come; and for the exception.
func TestRoleLaneForwardTheStreamDoesNotStoreIsDeliveryFailed(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startRoleLaneListeners(t, uri, nil, "role-lane-unstored")[0]
	client := connectPublisher(t, uri)
	bustest.NarrowStream(t, client.JS(), func(subject string) bool { return !strings.HasPrefix(subject, contracts.AgentTopicPrefix) })

	role := "role-lane-unstored-" + id.New()
	holderID := claimRoleThrough(t, listener, role)
	keepRegistered(t, listener, holderID)
	frames := receiveRoleForwards(t, client.Conn, holderID)
	holderSubject := contracts.LegacyAgentSubject(holderID)
	info, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the narrowed stream: %v", err)
	}
	if captured := slices.IndexFunc(info.Config.Subjects, func(subject string) bool { return bus.SubjectContains(subject, holderSubject) }); captured >= 0 {
		t.Fatalf("the narrowed stream still captures %s under %s; the row proves nothing about a forward it does not store", holderSubject, info.Config.Subjects[captured])
	}
	exceptions, err := client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to the role's exceptions: %v", err)
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}

	item := publishRoleMessage(t, client.Conn, role, "a forward nothing stores")
	gatherForwards(t, frames, 1)
	// The listener logs a forward's outcome before it frees the forward's slot, so once it has
	// logged an outcome for the one message it took and counts no forward outstanding, the
	// outcome it logged is the forward's only one.
	tally := settledRoleForwards(t, role, 1, listener)
	if stored := storedForwards(t, client, holderSubject); stored != 0 {
		t.Fatalf("the stream stored %d copies of event %s on %s, which the narrowed stream does not capture; the row proves nothing about a forward it does not store (the listener logged %s)",
			stored, item.EventID, holderSubject, tally)
	}
	if tally.received != 1 || tally.forwarded != 0 || tally.failed != 1 {
		t.Fatalf("the listener logged %s, want the one role message taken and its forward failed, none delivered:\n%s", tally, listener.Output.String())
	}
	if failed := countRecords(listener, "listener role forward failed", func(record map[string]any) bool {
		return record["event_id"] == item.EventID && strings.Contains(fmt.Sprint(record["error"]), bus.ErrForwardNotStored.Error())
	}); failed != 1 {
		t.Fatalf("the listener logged %d failed forwards of event %s naming %q, want one:\n%s", failed, item.EventID, bus.ErrForwardNotStored, listener.Output.String())
	}
	// The forwarder publishes the exception a failed forward raises before it frees the forward's
	// slot, so the exception is on its way once the listener has settled.
	testwait.Until(t, "the role's delivery exception for the forward nothing stored", func() (int, bool) {
		pending, _, err := exceptions.Pending()
		if err != nil {
			t.Fatalf("read the exception probe: %v", err)
		}
		return pending, pending > 0
	})
	assertDeliveryException(t, exceptions, item, "delivery_failed")
}
