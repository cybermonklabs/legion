package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// relayRefusedReplyLine is the line the relay writes for a reply whose subject names another
// session than the one its frame was sent to (sessionRelays.onReply).
const relayRefusedReplyLine = "session relay refused a reply naming another session than the one its frame was sent to; the frame is unchanged"

// sessionUser is a NATS user holding one session's own grant, the one the auth service admits a
// session with (natsgrant.Session): publish its replies (bus.SessionReplies) and its agent stream
// frames, subscribe its relay subject and its agent stream control subject. A publish the server
// refuses reaches the client only as an asynchronous error, so each refusal on its connection is
// recorded by subject.
type sessionUser struct {
	id, seed, public string
	mu               sync.Mutex
	refused          []string
}

func newSessionUser(t *testing.T, prefix string) *sessionUser {
	t.Helper()
	seed, public := testnats.User(t)
	return &sessionUser{id: prefix + id.New(), seed: seed, public: public}
}

// entry is the user's line of the server's authorization: natsgrant.Session's lists, deny lists
// included, as the auth service answers them.
func (s *sessionUser) entry() string {
	grant, err := natsgrant.Session(s.id)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("{ nkey: %q, permissions: %s }", s.public, grantPermissions(grant))
}

// grantPermissions is grant as the permissions of a user of a server's configuration: its publish
// and subscribe allow lists, each with its deny list where it has one, every entry quoted, a
// subscribe entry's queue group after its space as a grant writes one.
func grantPermissions(grant natsgrant.Permissions) string {
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = strconv.Quote(subject)
		}
		return strings.Join(quoted, ", ")
	}
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return fmt.Sprintf("{ allow: [%s] }", quote(allow))
		}
		return fmt.Sprintf("{ allow: [%s], deny: [%s] }", quote(allow), quote(deny))
	}
	return fmt.Sprintf("{ publish: %s, subscribe: %s }", rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny))
}

// connect connects to uri as the user and records every publish the server refuses it.
func (s *sessionUser) connect(t *testing.T, uri string) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, s.seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		const violation = `Permissions Violation for Publish to "`
		text := err.Error()
		at := strings.Index(text, violation)
		if at < 0 {
			return
		}
		subject, _, _ := strings.Cut(text[at+len(violation):], `"`)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.refused = append(s.refused, subject)
	}))
	if err != nil {
		t.Fatalf("connect as session %s: %v", s.id, err)
	}
	return conn
}

// refusals is every subject the server has refused the user a publish to so far.
func (s *sessionUser) refusals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.refused)
}

// startSessionGrantHub starts a NATS server whose listener user may do anything and whose other
// users are sessions, each holding its own grant (sessionUser), and a listener binary as machine
// machineID connected as the listener user. It returns the server's URL, the same URL carrying the
// listener user's credentials, and the listener.
func startSessionGrantHub(t *testing.T, machineID string, sessions ...*sessionUser) (string, string, *listenerProcess) {
	t.Helper()
	entries := make([]string, len(sessions))
	for i, user := range sessions {
		entries[i] = user.entry()
	}
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    %s
  ]
}
`, strings.Join(entries, "\n    "))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	listenerURI := asListenerUser(t, uri)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), listenerURI, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return uri, listenerURI, listener
}

// requireNotAcknowledged reads sessionID's consumer for a wait on it and answers what the server
// reports, or nil while there is no consumer: a relay that restarts at the ack floor deletes the
// consumer and creates it again there before it sends the message again (sessionRelays.restart).
// It fails the test at once on any other error, and when the ack floor reaches seq, since the
// message at seq was then acknowledged, in the words acknowledged makes of what the server
// reported.
func requireNotAcknowledged(ctx context.Context, t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64, acknowledged func(info *jetstream.ConsumerInfo) string) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := consumers.Info(ctx, sessionID)
	if errors.Is(err, bus.ErrSessionConsumerNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.AckFloor.Stream >= seq {
		t.Fatal(acknowledged(info))
	}
	return info
}

// requireStillPending waits until sessionID's consumer holds the message at seq for an ack - one
// message pending and the ack floor below it - and fails the test at once when the ack floor
// reaches seq, since the message was then acknowledged. requireNotAcknowledged returns nil for a
// missing consumer; this helper retries that result and a consumer with nothing pending.
func requireStillPending(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold the frame at seq %d for an ack", sessionID, seq), func() (string, bool) {
		info := requireNotAcknowledged(ctx, t, consumers, sessionID, seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("the consumer of %s has %d pending ack, ack floor %d; want the frame at seq %d still pending, acknowledged by nobody",
				sessionID, info.NumAckPending, info.AckFloor.Stream, seq)
		})
		if info == nil {
			return "no consumer yet", false
		}
		return fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 1
	})
}

// clientResendPause is how long the client a session runs pauses before it sends a refused call
// again: envoy-client's LISTENER_CALL_RETRY_DELAY_MS (packages/contracts/src/envoy-session.ts:67).
const clientResendPause = 250 * time.Millisecond

// registerAsTheClientDoes posts body to the listener's /v1/interests/subscribe as the test's
// shared-token caller and returns once the listener takes it (200), sending a 5xx again as the
// client a session runs does. envoy-client sends a 5xx once more after 250 ms (the 5xx branch of
// createEnvoyClient's request, packages/envoy-client/src/transport.ts; LISTENER_CALL_RETRY_DELAY_MS
// and LISTENER_CALL_ATTEMPTS, packages/contracts/src/envoy-session.ts:67 and :75), and pi-envoy
// and claude-envoy register again 20 to 40 s after a failed registration and then at every
// heartbeat (each plugin's heartbeat and its armRetry, whose delay is heartbeatRetryDelayMs of
// packages/envoy-client/src/envoy-settings.ts: ensureHeartbeat in
// packages/pi-envoy/extensions/envoy.ts, heartbeat in
// packages/claude-envoy/src/envoy-channel-server.ts). So a registration refused because the
// server answered the listener late - the 503 consumer_error of a session consumer call past its
// bound, or the bus-unavailable 503 of store work past its own - is a registration the session
// makes again, not one it never makes.
//
// Each 5xx is sent again after its Retry-After when it carries one, else after the client's own
// pause (clientResendPause). testwait.Until reports the last refusal if none is accepted.
// The client ignores Retry-After, but its plugins wait 20 to 40 s before the next registration.
// Honoring Retry-After here avoids retrying at 250 ms when the bus-unavailable response asks for
// a second. Any other status fails the row at once: the client does not retry it.
// A row that asserts a registration is refused must not use this helper.
func registerAsTheClientDoes(t *testing.T, port int, body string) {
	t.Helper()
	var request struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatalf("read the session id of the registration %s: %v", body, err)
	}
	ctx := testwait.Context(t)
	var sent int
	var retryAt time.Time
	last := "no registration was answered"
	// The registrations go out on a transport of this call's own, not on http.DefaultTransport:
	// another parallel test's httptest.Server.Close closes the default transport's idle
	// connections, and a registration about to reuse one of them fails
	// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md). Its idle
	// connections close when the helper returns.
	transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	testwait.Until(t, "the listener to accept the registration of "+request.SessionID, func() (string, bool) {
		if testwait.Now().Before(retryAt) {
			return last, false
		}
		sent++
		post, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", strings.NewReader(body))
		if err != nil {
			t.Fatalf("build the registration of %s: %v", request.SessionID, err)
		}
		post.Header.Set("Authorization", "Bearer "+listenerTestToken)
		post.Header.Set("Content-Type", "application/json")
		response, err := client.Do(post)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Sprintf("%s (registration %d had no answer by then: %v)", last, sent, err), false
			}
			t.Fatalf("registration %d of %s: %v", sent, request.SessionID, err)
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("registration %d of %s: read the answer: %v", sent, request.SessionID, err)
		}
		if response.StatusCode == http.StatusOK {
			return "", true
		}
		if response.StatusCode < http.StatusInternalServerError {
			t.Fatalf("registration %d of %s: status %d: %s", sent, request.SessionID, response.StatusCode, answer)
		}
		var refusal struct {
			Reason string `json:"reason"`
			Code   string `json:"code"`
		}
		_ = json.Unmarshal(answer, &refusal)
		reason := refusal.Reason
		if reason == "" {
			reason = refusal.Code
		}
		if reason == "" {
			reason = "none given"
		}
		pause, retryAfter := clientResendPause, response.Header.Get("Retry-After")
		if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
			pause = time.Duration(seconds) * time.Second
		}
		last = fmt.Sprintf("registration %d answered %d, reason %q, Retry-After %q: %s", sent, response.StatusCode, reason, retryAfter, bytes.TrimSpace(answer))
		retryAt = testwait.Now().Add(pause)
		t.Logf("%s; retrying after %s", last, pause)
		return last, false
	})
}

// Two sessions behind one real listener, each holding its own grant. s2 holds a frame unwritten
// (received, no done) and s1 answers done for it twice: on s2's own reply subject, which s1's
// grant does not let it publish to, and on its own reply prefix carrying s2's frame token, which
// its grant does. Neither moves the frame: the server refuses the first and the relay refuses the
// second, logging it. s2 is still delivered the frame when it registers a new epoch, and its own
// done acknowledges it.
//
// If s2 leaves its oldest frame unanswered for 3 s, the relay takes s2 for unreachable
// (relayReceiptWait): it pauses, forgets the tokens of the frames it sent, and restarts at the ack
// floor, deleting and creating the consumer again and sending the frame again under a new token.
// So the row forges on the newest frame s2 has received, forges again when a newer one comes, and
// reads "acknowledged away" as the ack floor reaching the frame, never as nothing pending or no
// consumer.
func TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t *testing.T) {
	t.Parallel()
	testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t, false)
}

// An epoch-1 frame that arrives late, after the epoch change, still counts as stale. The row is
// TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt's, except that after the
// forgeries s2's consumer is deleted and s2 registers epoch-1 again, which recreates the consumer
// the way a lost consumer and the session's next heartbeat do, while s2's callback holds the next
// epoch-1 frame it gets before queueing it. Released only after the epoch-2 barrier, that frame is
// the first queued, yet it is no current delivery: a done on its token must cause no +ACK of the
// held frame before a live-token +WPI (the relay stale-token assertion in awaitLiveRelayFrame). The
// control is the relay final control: a frame received after the barrier draws a +WPI for its
// progress reply on its live token, and s2's own done then acknowledges it.
func TestAnotherSessionsDoneStillDeliversAfterALateFrameFromThePreviousEpoch(t *testing.T) {
	t.Parallel()
	testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t, true)
}

func testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t *testing.T, lateFrame bool) {
	t.Helper()
	s1, s2 := newSessionUser(t, "ses_one_"), newSessionUser(t, "ses_two_")
	uri, listenerURI, listener := startSessionGrantHub(t, "relay-reply-sessions", s1, s2)
	consumers := observeConsumers(t, listenerURI)
	// The row's own publisher, as connectPublisher connects it, with its own timers and its bound on
	// an acknowledgement held to the give-up (heldToTheGiveUp): its two publishes end when the stream
	// acknowledges them, not at the bus's publish bound on the machine's clock (publishBound in
	// internal/bus, 5 s), which a loaded server's acknowledgement outlasts.
	publisher := connectPublisher(t, listenerURI, bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	acks := watchRelayAcks(t, publisher.Conn, s2.id)
	one := startSessionStandInOn(t, s1.connect(t, uri), s1.id, answerDone)
	var holdFrame atomic.Bool
	frameHeld, releaseFrame := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFrame) })
	two := startSessionStandInOn(t, s2.connect(t, uri), s2.id, func(relayedFrame) []string {
		if holdFrame.CompareAndSwap(true, false) {
			close(frameHeld)
			<-releaseFrame
		}
		return []string{relayReplyReceived}
	})
	t.Cleanup(release)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s1.id, "epoch-1"))
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-1"))
	awaitRelayInitialNoticeApplied(t, listener, s2.id)

	publish(t, publisher, newEnvelope("agent", contracts.LegacyAgentSubject(s1.id), "for one"))
	ownFrame := one.receive(t, 1)[0]
	awaitAcked(t, consumers, s1.id, ownFrame.seq)
	held := newEnvelope("agent", contracts.LegacyAgentSubject(s2.id), "for two")
	publish(t, publisher, held)
	heldFrame := two.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{heldFrame}, held)

	// Each frame's reply subject is the listener's inbox, the session the frame went to and a
	// random token: <inbox>.<session id>.<token>.
	inbox := ownFrame.listener()
	for _, frame := range []struct {
		session string
		reply   string
	}{{s1.id, ownFrame.msg.Reply}, {s2.id, heldFrame.msg.Reply}} {
		token, ok := strings.CutPrefix(frame.reply, inbox+"."+frame.session+".")
		if !ok || len(token) != 26 || strings.Contains(token, ".") {
			t.Fatalf("a frame of %s carries reply subject %q, want %s.%s.<26-character token>", frame.session, frame.reply, inbox, frame.session)
		}
	}
	token := func(frame relayedFrame) string { return frame.msg.Reply[strings.LastIndex(frame.msg.Reply, ".")+1:] }
	// newest drains the frames s2 has received since frame and returns the newest queued frame.
	// A frame of an earlier run of the relay is the same message again.
	newest := func(frame relayedFrame) relayedFrame {
		for {
			select {
			case next := <-two.frames:
				requireFrames(t, []relayedFrame{next}, held)
				frame = next
			default:
				return frame
			}
		}
	}
	t.Logf("s1's own frame was answered on %s; s2's frame waits on %s", ownFrame.msg.Reply, heldFrame.msg.Reply)

	// First forgery: s1's done on s2's own reply subject. The server refuses it under s1's grant,
	// whatever the token; under a grant admitting every _INBOX. subject it reaches the relay as s2's
	// own done and the frame is acknowledged away, which this wait names as soon as it sees it.
	refusedSubject := heldFrame.msg.Reply
	one.reply(heldFrame, relayReplyDone)
	ctx := testwait.Context(t)
	testwait.Until(t, "the server to refuse s1's done on "+refusedSubject, func() ([]string, bool) {
		refusals := s1.refusals()
		if slices.Contains(refusals, refusedSubject) {
			return refusals, true
		}
		requireNotAcknowledged(ctx, t, consumers, s2.id, heldFrame.seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("s1's done on s2's reply subject %s acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				refusedSubject, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		})
		return refusals, false
	})
	// Second forgery: s1's done on its own reply prefix, which its grant admits, carrying the token
	// of s2's newest frame. The relay refuses it and says so; a relay that took it would acknowledge
	// s2's frame away, which this wait names as soon as it sees it. A frame that comes after the
	// forgery is forged on again: the relay forgot the token the forgery carried.
	forge := func(frame relayedFrame) string {
		forged := frame.listener() + "." + s1.id + "." + token(frame)
		one.reply(relayedFrame{msg: &natsgo.Msg{Reply: forged}}, relayReplyDone)
		t.Logf("s1 forges %s on s2's frame %s", forged, frame.msg.Reply)
		return forged
	}
	heldFrame = newest(heldFrame)
	forged := forge(heldFrame)
	refusedLine := []string{`"msg":"` + relayRefusedReplyLine + `"`, `"session_id":"` + s2.id + `"`, `"reply_session_id":"` + s1.id + `"`}
	testwait.Until(t, "the listener to log that it refused s1's done on its own prefix carrying s2's frame token", func() (string, bool) {
		output := listener.Output.String()
		for line := range strings.SplitSeq(output, "\n") {
			if !slices.ContainsFunc(refusedLine, func(field string) bool { return !strings.Contains(line, field) }) {
				return line, true
			}
		}
		requireNotAcknowledged(ctx, t, consumers, s2.id, heldFrame.seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("s1's done on %s, its own prefix carrying s2's frame token, acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				forged, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		})
		if next := newest(heldFrame); next.msg != heldFrame.msg {
			heldFrame = next
			forged = forge(heldFrame)
		}
		return "the last forgery " + forged + "; the listener's output: " + output, false
	})
	if lateFrame {
		// Keep an epoch-1 delivery inside the stand-in's callback, before it enters
		// two.frames. Re-registration recreates the deleted consumer, as a lost
		// consumer followed by a session heartbeat does. The consumer delivered s2's
		// frame, so the delete waits for its stored state first: a create of the same
		// name meets a state write still under way otherwise (awaitSessionConsumerStored).
		holdFrame.Store(true)
		name, ok := bus.SessionConsumerName(s2.id)
		if !ok {
			t.Fatalf("consumer name of %s is invalid", s2.id)
		}
		awaitSessionConsumerStored(t, publisher.Conn, s2.id)
		if err := publisher.JS().DeleteConsumer(bus.Stream, name, natsgo.Context(ctx)); err != nil {
			t.Fatalf("delete the consumer of %s: %v", s2.id, err)
		}
		registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-1"))
		testwait.Receive(t, "an epoch-1 frame held before the stand-in queues it", frameHeld)
	}
	requireStillPending(t, consumers, s2.id, heldFrame.seq)

	// Registration only enqueues the new epoch. First join its application and the old run's
	// return or the retained run's pull-ready mark. Then probe known old tokens separately from
	// the frames received after that barrier. Only a live token's +WPI permits the final done
	// loop; an old token's +ACK must not masquerade as a current delivery.
	awaitSessionConsumerStored(t, publisher.Conn, s2.id)
	preEpoch := newest(heldFrame)
	beforeEpoch := len(listener.Output.String())
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-2"))
	awaitRelayEpochApplied(t, listener, s2.id, beforeEpoch)
	release()
	stale := []relayedFrame{heldFrame, preEpoch}
	if lateFrame {
		// The held callback enters the queue first after release. It is an epoch-1 copy,
		// not evidence of a current delivery, even though it reaches this reader now.
		late := two.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{late}, held)
		stale = append(stale, late)
	}
	current := awaitLiveRelayFrame(t, two, acks, stale, held)
	for _, frame := range current {
		two.reply(frame, relayReplyDone)
	}
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold 0 pending ack with everything through %d acked", s2.id, heldFrame.seq), func() (string, bool) {
		for {
			select {
			case next := <-two.frames:
				requireFrames(t, []relayedFrame{next}, held)
				two.reply(next, relayReplyDone)
			default:
				info, err := consumers.Info(ctx, s2.id)
				if errors.Is(err, bus.ErrSessionConsumerNotFound) {
					return "no consumer yet", false
				}
				if err != nil {
					t.Fatalf("read the consumer of %s: %v", s2.id, err)
				}
				return fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 0 && info.AckFloor.Stream >= heldFrame.seq
			}
		}
	})

	if got := s1.refusals(); !slices.Equal(got, []string{refusedSubject}) {
		t.Fatalf("the server refused s1 publishes to %v, want only s2's reply subject %s", got, refusedSubject)
	}
	if got := s2.refusals(); len(got) != 0 {
		t.Fatalf("the server refused s2 publishes to %v, want none: its replies are under its own prefix", got)
	}
}

// watchRelayAcks observes the real consumer replies, as watchEdgeNaks does. The observer owns
// another connection, so a session grant is never widened for this observation.
func watchRelayAcks(t *testing.T, conn *natsgo.Conn, sessionID string) *natsgo.Subscription {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	acks, err := conn.SubscribeSync("$JS.ACK." + bus.Stream + "." + name + ".>")
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgments: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = acks.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start watching %s's acknowledgments: %v", sessionID, err)
	}
	return acks
}

// awaitLiveRelayFrame probes old tokens before sending progress on any later frame. All these
// replies use the same session connection and the relay's one onReply subscription. Its +WPI
// therefore follows any +ACK the old-token probes caused, on the same consumer connection.
// No earlier progress reply was sent. A +WPI must name the held sequence and a delivery just
// probed after the barrier. A queued stale callback alone cannot satisfy this wait.
func awaitLiveRelayFrame(t *testing.T, standIn *sessionStandIn, acks *natsgo.Subscription, stale []relayedFrame, held contracts.Envelope) []relayedFrame {
	t.Helper()
	ctx := testwait.Context(t)
	seq := stale[0].seq
	for _, frame := range stale {
		requireFrames(t, []relayedFrame{frame}, held)
		standIn.reply(frame, relayReplyDone)
	}
	var frames []relayedFrame
	probed := map[uint64]bool{}
	testwait.Until(t, fmt.Sprintf("relay final control to observe a live-token +WPI for held stream seq %d after the epoch barrier", seq), func() (string, bool) {
		for {
			select {
			case frame := <-standIn.frames:
				requireFrames(t, []relayedFrame{frame}, held)
				if frame.seq != seq {
					t.Fatalf("relay final control received stream seq %d, want held stream seq %d", frame.seq, seq)
				}
				delivered, err := strconv.ParseUint(frame.msg.Header.Get(relayHeaderDelivered), 10, 64)
				if err != nil {
					t.Fatalf("relay final control received a frame without a numeric delivery: %v", err)
				}
				frames = append(frames, frame)
				probed[delivered] = true
				standIn.reply(frame, relayReplyProgress)
			default:
				pending, _, err := acks.Pending()
				if err != nil {
					t.Fatalf("count the relay's observed acknowledgments: %v", err)
				}
				for range pending {
					msg, err := acks.NextMsgWithContext(ctx)
					if err != nil {
						t.Fatalf("read the relay's consumer acknowledgment: %v", err)
					}
					ack, ok := readAck(msg)
					if !ok {
						t.Fatalf("read the delivery named by acknowledgment %q (%q): invalid metadata", msg.Subject, msg.Data)
					}
					if ack.seq != seq {
						continue
					}
					if ack.answer == "+ACK" {
						t.Fatalf("relay stale-token assertion: +ACK for held stream seq %d delivery %d before a current delivery's live-token +WPI", seq, ack.delivered)
					}
					if ack.answer == "+WPI" {
						if !probed[ack.delivered] {
							t.Fatalf("relay final control observed +WPI for unprobed stream seq %d delivery %d", seq, ack.delivered)
						}
						t.Logf("relay final control observed live-token +WPI for held stream seq %d delivery %d", seq, ack.delivered)
						return "", true
					}
				}
				return fmt.Sprintf("%d post-barrier frames probed, no live-token +WPI", len(frames)), false
			}
		}
	})
	return frames
}

// The lifecycle lines of a session's relay (relayRunIDs): the application of a registration
// notice (sessionRelays.apply), a run's pull ready after it forgot its earlier pull's frames
// (relayNATS) and a run's return (sessionRelays.start).
const (
	relayNoticeAppliedLine = "session relay applied a registration notice"
	relayPullReadyLine     = "session relay pull ready"
	relayRunReturnedLine   = "session relay run returned"
)

// relayLifecycle is one lifecycle line of a listener's relay, as the listener logs it in JSON.
type relayLifecycle struct {
	Message     string
	SessionID   string
	NewEpoch    bool
	Heard       uint64
	PreviousRun uint64
	Run         uint64
	Replaced    bool
	RestartedAt uint64
}

// relayLifecycleLines ignores non-JSON output and other messages. A matching lifecycle record
// must carry every field its barrier reads. JSON numbers are parsed as uint64 without rounding;
// zero is a valid marker, but absence, null, a fraction or a string is not.
func relayLifecycleLines(t *testing.T, output, sessionID, msg string) iter.Seq2[relayLifecycle, string] {
	return func(yield func(relayLifecycle, string) bool) {
		for line := range strings.SplitSeq(output, "\n") {
			var fields map[string]any
			decoder := json.NewDecoder(strings.NewReader(line))
			decoder.UseNumber()
			if decoder.Decode(&fields) != nil || fields["msg"] != msg {
				continue
			}
			id, ok := fields["session_id"].(string)
			if !ok || id == "" {
				t.Fatalf("relay lifecycle field session_id must be a nonempty string: %s", line)
			}
			if id != sessionID {
				continue
			}
			number := func(key string) uint64 {
				raw, ok := fields[key].(json.Number)
				value, err := strconv.ParseUint(string(raw), 10, 64)
				if !ok || err != nil {
					t.Fatalf("relay lifecycle field %s must be a present uint64 JSON number: %s", key, line)
				}
				return value
			}
			boolean := func(key string) bool {
				value, ok := fields[key].(bool)
				if !ok {
					t.Fatalf("relay lifecycle field %s must be a present JSON boolean: %s", key, line)
				}
				return value
			}
			record := relayLifecycle{Message: msg, SessionID: id, Run: number("run_id")}
			switch msg {
			case relayNoticeAppliedLine:
				record.NewEpoch = boolean("new_epoch")
				record.Heard = number("heard")
				record.PreviousRun = number("previous_run_id")
				record.Replaced = boolean("replaced")
				record.RestartedAt = number("restarted_at")
			case relayPullReadyLine:
				record.RestartedAt = number("restarted_at")
			}
			if !yield(record, line) {
				return
			}
		}
	}
}

// awaitRelayInitialNoticeApplied waits for the listener to apply sessionID's initial registration
// notice; a row calls it before publishing or taking a later output offset. The relay may have
// started from a cache change, so its deliveries alone do not join this notice.
// Unlike the later epoch barrier, this registration may have found no previous run.
func awaitRelayInitialNoticeApplied(t *testing.T, listener *listenerProcess, sessionID string) {
	t.Helper()
	testwait.Until(t, "the listener to apply "+sessionID+"'s initial registration notice", func() (string, bool) {
		output := listener.Output.String()
		for record, line := range relayLifecycleLines(t, output, sessionID, relayNoticeAppliedLine) {
			if record.NewEpoch {
				return line, true
			}
		}
		return output, false
	})
}

// awaitRelayEpochApplied waits for listener to apply sessionID's first registration notice with a
// new epoch logged past offset after in its output, then joins the lifecycle fact its decision
// requires:
//   - a notice that replaced the run waits for that run's return line, written once the run has
//     forgotten or handed over every frame it sent, a run its cancellation found paused included,
//     which writes no hand-over line;
//   - a notice that kept the run waits for that run's pull-ready line for a successful restart at
//     or after max(heard, restarted_at) from the notice, after its earlier pull's frames are forgotten.
//
// A retained run can write that pull-ready line and send valid fresh frames before the notice is
// logged. This barrier does not retire those frames. A later successful restart also suffices if
// the notice's restart failed. awaitLiveRelayFrame separately probes old tokens and requires a live
// token's +WPI before the final done loop.
//
// The branch is the one the listener's own line names, never one read off a clock. A notice with
// no run before or after it fails the test: the session's relay must have been running.
func awaitRelayEpochApplied(t *testing.T, listener *listenerProcess, sessionID string, after int) {
	t.Helper()
	notice := testwait.Until(t, "the listener to apply "+sessionID+"'s registration of a new epoch", func() (relayLifecycle, bool) {
		output := listener.Output.String()
		for record, line := range relayLifecycleLines(t, output[after:], sessionID, relayNoticeAppliedLine) {
			if record.NewEpoch {
				t.Logf("the new epoch's notice: %s", line)
				return record, true
			}
		}
		return relayLifecycle{}, false
	})
	if notice.PreviousRun == 0 || notice.Run == 0 {
		t.Fatalf("the listener applied %s's new epoch with no run before or after it, want its relay running throughout: %+v", sessionID, notice)
	}
	what, msg := fmt.Sprintf("run %d of %s's relay to return", notice.PreviousRun, sessionID), relayRunReturnedLine
	retired := func(record relayLifecycle) bool { return record.Run == notice.PreviousRun }
	if !notice.Replaced {
		from := max(notice.Heard, notice.RestartedAt)
		what, msg = fmt.Sprintf("run %d of %s's relay to be pulling from a restart at mark %d or later", notice.Run, sessionID, from), relayPullReadyLine
		retired = func(record relayLifecycle) bool { return record.Run == notice.Run && record.RestartedAt >= from }
	}
	line := testwait.Until(t, what, func() (string, bool) {
		output := listener.Output.String()
		for record, line := range relayLifecycleLines(t, output, sessionID, msg) {
			if retired(record) {
				return line, true
			}
		}
		return output, false
	})
	t.Logf("the epoch lifecycle barrier: %s", line)
}

// A session holding only its own grant answers every request the listener makes of it: each relay
// frame's received and done, which acknowledge the frame, and the send route's connection probe,
// whose reply subject names the session too. The server refuses none of its replies before the
// test publishes a marker subject the grant must refuse.
//
// The session registers the three delivery modes, as a plugin whose conversation takes messages
// does: a probed session that advertises none answers a plain send no_receiver (sendHandler), and
// this row reads connected.
func TestASessionOnItsOwnGrantAnswersItsFramesAndTheConnectionProbe(t *testing.T) {
	t.Parallel()
	s1 := newSessionUser(t, "ses_own_grant_")
	uri, listenerURI, listener := startSessionGrantHub(t, "relay-own-grant", s1)
	consumers := observeConsumers(t, listenerURI)
	publisher := connectPublisher(t, listenerURI, bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	one := startSessionStandInOn(t, s1.connect(t, uri), s1.id, answerDone)
	registerAsTheClientDoes(t, listener.port, fmt.Sprintf(
		`{"session_id":%q,"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"epoch-1"},"capabilities":["aside","btw","steer"]}`, s1.id))

	item := newEnvelope("agent", contracts.LegacyAgentSubject(s1.id), "for the session")
	publish(t, publisher, item)
	frame := one.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	awaitAcked(t, consumers, s1.id, frame.seq)

	started := time.Now()
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source":"agent","source_session":"ses_sender","message":"are you there?"}`, s1.id))
	elapsed := time.Since(started)
	if status != http.StatusOK || !strings.Contains(body, `"state":"`+sessionStateConnected+`"`) {
		t.Fatalf("the send answered %d %s, want 200 and state connected", status, body)
	}
	if probed := one.probed.Load(); probed != 1 {
		t.Fatalf("the session was probed %d times, want once", probed)
	}
	reply := *one.probeReply.Load()
	if !bus.SubjectContains(bus.SessionReplies(s1.id), reply) {
		t.Fatalf("the probe asked on reply subject %q, which the session's grant entry %q does not admit", reply, bus.SessionReplies(s1.id))
	}
	t.Logf("the send answered connected after %s; the probe asked on %s", elapsed, reply)
	// The server handles publishes in order on this connection. Its asynchronous error handler
	// also runs in order, so seeing the marker refusal accounts for all preceding replies.
	const marker = "test.refused-publish-marker"
	if err := one.conn.Publish(marker, nil); err != nil {
		t.Fatalf("publish the refusal marker: %v", err)
	}
	if err := one.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the refusal marker: %v", err)
	}
	got := testwait.Until(t, "the server to refuse the publish marker", func() ([]string, bool) {
		refusals := s1.refusals()
		return refusals, slices.Contains(refusals, marker)
	})
	if !slices.Equal(got, []string{marker}) {
		t.Fatalf("the server refused the session publishes to %v, want only marker %s", got, marker)
	}
}

// countingAcker is the acker of a frame whose answers are counted rather than sent.
type countingAcker struct {
	acks, inProgress, naks atomic.Int32
}

func (a *countingAcker) Ack() error                       { a.acks.Add(1); return nil }
func (a *countingAcker) InProgress() error                { a.inProgress.Add(1); return nil }
func (a *countingAcker) NakWithDelay(time.Duration) error { a.naks.Add(1); return nil }

// A reply whose subject names another session than the frame's moves nothing, whatever its word:
// no answer to the server, the frame still awaited and not marked answered, and the run's pause
// backoff untouched. The first is logged and the next held back, until relayRefusedReplyLogEvery
// has passed, when the next line says how many it held. The control is the frame's own session's
// done, on the same token, which acks it and ends it.
func TestAReplyNamingAnotherSessionMovesNoFrame(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	fake := clocktest.New(time.Unix(0, 0))
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs), clock: fake}
	run := &relayRun{sessionID: "ses_two", outstanding: map[string]*relayFrame{}}
	acker := &countingAcker{}
	const token = "TOKENOFTHEFRAMEOFSESTWO234"
	frame := &relayFrame{run: run, acker: acker, sentAt: fake.Now(), delivered: 1}
	relays.frames[token] = frame
	run.outstanding[token] = frame
	forge := func(word string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_one." + token, Data: []byte(word)})
	}

	words := []string{relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak}
	for _, word := range words {
		forge(word)
	}
	if acker.acks.Load()+acker.inProgress.Load()+acker.naks.Load() != 0 {
		t.Fatalf("another session's replies answered the server: %d acks, %d in progress, %d naks",
			acker.acks.Load(), acker.inProgress.Load(), acker.naks.Load())
	}
	if relays.frames[token] != frame || run.outstanding[token] != frame || frame.answered || run.answered.Load() {
		t.Fatal("another session's replies changed the frame: it is no longer awaited, or it is marked answered")
	}
	refusals := func() []string {
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
			if strings.Contains(line, relayRefusedReplyLine) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	first := refusals()
	if len(first) != 1 {
		t.Fatalf("the relay logged %d refusals for %d replies within a minute, want the first alone:\n%s", len(first), len(words), logs.String())
	}
	for _, field := range []string{`"session_id":"ses_two"`, `"reply_session_id":"ses_one"`, `"reply":"received"`, `"held":0`} {
		if !strings.Contains(first[0], field) {
			t.Fatalf("the first refusal line carries no %s: %s", field, first[0])
		}
	}

	fake.Advance(relayRefusedReplyLogEvery + time.Second)
	forge(relayReplyDone)
	lines := refusals()
	if len(lines) != 2 {
		t.Fatalf("the relay logged %d refusals once a minute had passed, want 2:\n%s", len(lines), logs.String())
	}
	for _, field := range []string{`"reply":"done"`, `"held":3`} {
		if !strings.Contains(lines[1], field) {
			t.Fatalf("the second refusal line carries no %s: %s", field, lines[1])
		}
	}
	if acker.acks.Load()+acker.inProgress.Load()+acker.naks.Load() != 0 || relays.frames[token] != frame {
		t.Fatal("the logged refusal moved the frame")
	}

	relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_two." + token, Data: []byte(relayReplyDone)})
	if acker.acks.Load() != 1 || relays.frames[token] != nil || run.outstanding[token] != nil || !run.answered.Load() {
		t.Fatalf("the frame's own session's done: %d acks, frame still awaited %t, run answered %t; want one ack and the frame ended",
			acker.acks.Load(), relays.frames[token] != nil, run.answered.Load())
	}
}

// The session a reply names is the first token after the reply prefix, since a session id holds
// no dot (bus.SessionConsumerName), and the rest is the token. So ses_two's own reply subject with
// a token past its id, ses_two.x.<ses_two's frame token>, names ses_two and the token
// x.<ses_two's frame token>, which no frame holds: it moves nothing and logs nothing, whatever its
// word. The refusal line is still free for a reply that does name another session than its
// frame's, which is the control: ses_three's done on ses_two's token, logged with ses_three as the
// session the reply names.
//
// Read from the last dot, the same subject named session "ses_two.x" against ses_two's own frame
// and took the refusal line, which writes one line a minute: any session could hold that line
// with a token of its own, and a forgery in the same minute showed only as a count.
func TestAReplyWithATokenPastItsSessionIDMovesNoFrameAndLogsNothing(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs)}
	run := &relayRun{sessionID: "ses_two", outstanding: map[string]*relayFrame{}}
	acker := &countingAcker{}
	const token = "TOKENOFTHEFRAMEOFSESTWO234"
	frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1}
	relays.frames[token] = frame
	run.outstanding[token] = frame

	for _, word := range []string{relayReplyReceived, relayReplyProgress, relayReplyDone, relayReplyNak} {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_two.x." + token, Data: []byte(word)})
	}
	if acker.acks.Load()+acker.inProgress.Load()+acker.naks.Load() != 0 {
		t.Fatalf("replies on ses_two.x.<token> answered the server: %d acks, %d in progress, %d naks",
			acker.acks.Load(), acker.inProgress.Load(), acker.naks.Load())
	}
	if relays.frames[token] != frame || run.outstanding[token] != frame || frame.answered || run.answered.Load() {
		t.Fatal("replies on ses_two.x.<token> changed the frame: it is no longer awaited, or it is marked answered")
	}
	if strings.Contains(logs.String(), relayRefusedReplyLine) {
		t.Fatalf("replies on ses_two.x.<token> took the refusal line:\n%s", logs.String())
	}

	relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_three." + token, Data: []byte(relayReplyDone)})
	var refusals []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, relayRefusedReplyLine) {
			refusals = append(refusals, line)
		}
	}
	if len(refusals) != 1 {
		t.Fatalf("the relay logged %d refusals for ses_three's done on ses_two's token, want 1:\n%s", len(refusals), logs.String())
	}
	for _, field := range []string{`"session_id":"ses_two"`, `"reply_session_id":"ses_three"`, `"reply":"done"`, `"held":0`} {
		if !strings.Contains(refusals[0], field) {
			t.Fatalf("the refusal line carries no %s: %s", field, refusals[0])
		}
	}
	if acker.acks.Load()+acker.inProgress.Load()+acker.naks.Load() != 0 || relays.frames[token] != frame {
		t.Fatal("ses_three's done moved ses_two's frame")
	}
}

// onReply is the one callback that carries every session's receipts on an edge replica's relay
// connection, run one at a time (nats.go). The re-mark a nak'd gap-marked frame owes is a KV read
// and write (reMarkWithheldGap), so onReply runs it in a goroutine: a slow re-mark of one
// session's frame holds up no other session's receipt.
func TestANakGapReMarkRunsOffTheReceiptCallback(t *testing.T) {
	t.Parallel()
	frameFor := func(relays *sessionRelays, sessionID, token, gapMark string) *countingAcker {
		run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
		acker := &countingAcker{}
		frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1, gapMark: gapMark}
		relays.framesMu.Lock()
		relays.frames[token] = frame
		run.outstanding[token] = frame
		relays.framesMu.Unlock()
		return acker
	}
	nak := func(relays *sessionRelays, sessionID, token string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + token, Data: []byte(relayReplyNak)})
	}

	t.Run("a slow re-mark does not block another session's receipt", func(t *testing.T) {
		relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test")}
		started, release := make(chan struct{}), make(chan struct{})
		// naked and done close as the row's own two goroutines return. Each goroutine is marked
		// started just before its go statement, so the cleanup joins only the ones the row reached.
		naked, done := make(chan struct{}), make(chan struct{})
		var nakStarted, doneStarted atomic.Bool
		joinIfStarted := func(what string, marked *atomic.Bool, returned <-chan struct{}) {
			if !marked.Load() {
				return
			}
			wait := testwait.UntilGiveUp(t)
			if t.Failed() {
				wait = testwait.CleanupShare
			}
			if _, joined := testwait.Within(returned, wait); !joined {
				t.Errorf("%s did not return after the re-mark's release in cleanup", what)
			}
		}
		relays.reMark = func(string) {
			close(started)
			<-release
		}
		// The cleanup releases the re-mark and then joins the goroutine scheduleReMark runs it on,
		// which clears the session's in-flight mark as it returns, so the re-mark outlives no exit of
		// the row. It then joins each of the row's own goroutines that started, which the release lets
		// return where a Receive below gave up. The two joins are deferred, so they run after the
		// re-mark's wait even where that wait gives up and ends the cleanup.
		t.Cleanup(func() {
			close(release)
			defer joinIfStarted("the other session's done", &doneStarted, done)
			defer joinIfStarted("the slow session's nak", &nakStarted, naked)
			testwait.Until(t, "the slow session's re-mark to finish once released", func() (string, bool) {
				relays.reMarkMu.Lock()
				defer relays.reMarkMu.Unlock()
				if relays.reMarking["ses_slow"] {
					return "the re-mark is still in flight", false
				}
				return "", true
			})
		})
		frameFor(relays, "ses_slow", "TOKENOFTHESLOWSESSIONSFRAME1", "a-gap-mark")
		otherAcker := frameFor(relays, "ses_other", "TOKENOFTHEOTHERSESSIONFRAME2", "")

		// The slow session's gap-marked frame is nak'd on a goroutine of the test's own, so onReply
		// must hand the re-mark off and return for this call to return at once while the re-mark
		// blocks. Run synchronously (the revert), onReply blocks here, and the row fails with the
		// message below rather than hanging the package until the go test timeout.
		nakStarted.Store(true)
		go func() {
			nak(relays, "ses_slow", "TOKENOFTHESLOWSESSIONSFRAME1")
			close(naked)
		}()
		testwait.Receive(t, "onReply to return without waiting for the gap re-mark", naked)
		testwait.Receive(t, "the gap re-mark to start", started)
		// The re-mark is still blocked. The other session's done is acked at once.
		doneStarted.Store(true)
		go func() {
			relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_other.TOKENOFTHEOTHERSESSIONFRAME2", Data: []byte(relayReplyDone)})
			close(done)
		}()
		testwait.Receive(t, "the other session's receipt to finish while the re-mark is held", done)
		if otherAcker.acks.Load() != 1 {
			t.Fatalf("the other session's done acked %d times while the re-mark blocked, want 1", otherAcker.acks.Load())
		}
	})

	t.Run("a re-mark runs only for a nak carrying a gap mark", func(t *testing.T) {
		relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test")}
		var reMarked []string
		relays.reMark = func(sessionID string) {
			relays.reMarkMu.Lock()
			reMarked = append(reMarked, sessionID)
			relays.reMarkMu.Unlock()
		}
		// onReply schedules a re-mark before returning. After the plain nak, an unexpected
		// re-mark is either still scheduled or has already recorded its call.
		frameFor(relays, "ses_plain", "TOKENOFAPLAINSESSIONFRAME001", "")
		nak(relays, "ses_plain", "TOKENOFAPLAINSESSIONFRAME001")
		relays.reMarkMu.Lock()
		plainScheduled, plainCalls := relays.reMarking["ses_plain"], len(reMarked)
		relays.reMarkMu.Unlock()
		if plainScheduled || plainCalls != 0 {
			t.Fatalf("a nak with no gap mark scheduled a re-mark (%t) or called it (%d), want neither", plainScheduled, plainCalls)
		}
		// A nak of a gap-marked frame runs the re-mark once.
		frameFor(relays, "ses_marked", "TOKENOFAMARKEDSESSIONFRAME01", "a-gap-mark")
		nak(relays, "ses_marked", "TOKENOFAMARKEDSESSIONFRAME01")
		got := testwait.Until(t, "the marked session's re-mark to finish", func() ([]string, bool) {
			relays.reMarkMu.Lock()
			defer relays.reMarkMu.Unlock()
			if relays.reMarking["ses_marked"] {
				return nil, false
			}
			return slices.Clone(reMarked), true
		})
		if !slices.Equal(got, []string{"ses_marked"}) {
			t.Fatalf("re-mark was called for %v, want [ses_marked]", got)
		}
	})
}

// A frame of a session this replica admitted no registration of is held unacknowledged, for the
// consumer to deliver again once the session registers here, never acknowledged away: edgeWithholds
// answers frameHold for it (the relay loop's `case frameHold: continue`), not frameDrop (which
// acknowledges and counts). This row fails if a not-admitted frame is acknowledged instead of held.
func TestTheRelayHoldsANotAdmittedFrameRatherThanAcknowledgingIt(t *testing.T) {
	t.Parallel()
	m := &sessionRelays{repositories: &edgeRepositories{}, delivery: &sessionDelivery{}}
	msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject("ses_unadmitted"), Data: []byte(`{"topic":"notifications.agent.ses_unadmitted"}`)}
	if verdict := m.edgeWithholds("ses_unadmitted", msg); verdict.action != frameHold {
		t.Fatalf("edgeWithholds for a session this replica admitted no registration of = action %d, reason %q; want it held (frameHold, unacknowledged), not acknowledged away",
			verdict.action, verdict.reason)
	}
}

// The relay loop holds a frame of a session this replica no longer admits rather than
// acknowledging it: edgeWithholds answers frameHold, and the loop's `case frameHold: continue`
// leaves the frame pending for the consumer to deliver it again once the session registers here.
// The session is admitted when relayNATS passes its own not-admitted guard, and the admission is
// forgotten during the restart's stored-row read, before the first frame is pulled, so the loop
// reaches the hold with no admission - the window a prune opens before the relay applies the same
// pass's lapse. This row fails if the loop acknowledges a held frame (acknowledgeWithheld in place
// of the continue): the consumer's ack floor would then pass the frame.
func TestTheRelayLoopHoldsAFrameWhoseAdmissionWasForgotten(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	grant, err := newEdgeGrant("edge-a", []string{"PRIV"}, met)
	if err != nil {
		t.Fatalf("the edge's grant: %v", err)
	}
	rig := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant)
	rig.relays.clock = clocktest.New(time.Unix(0, 0))
	rig.relays.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(met)}

	const sessionID = "ses_relay_loop_hold"
	agent := contracts.LegacyAgentSubject(sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig.requireConsumer(t, sessionID)
	_, seq := rig.storeEvent(t, agent)

	// Admit the session so relayNATS enters its loop, then forget the admission during the
	// restart's stored-row read, before the first frame is pulled: the loop then judges the frame
	// with no admission, as it does in the window between a prune and the relay applying the lapse.
	rig.deps.consumers.admissions.admit(sessionID, []string{"PRIV"})
	var once sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() {
			rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		wait := testwait.UntilGiveUp(t)
		if t.Failed() {
			wait = testwait.CleanupShare
		}
		if _, joined := testwait.Within(done, wait); !joined {
			t.Errorf("the relay loop did not stop after cancellation in cleanup")
		}
	})
	go func() {
		defer close(done)
		rig.relays.relayNATS(ctx, &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}})
	}()
	// Wait for the loop to pull the frame; it then holds it (or, under the mutation, acknowledges it).
	reads := testwait.Context(t)
	testwait.Eventually(t, "the relay to pull the held frame", func() bool {
		info, infoErr := rig.consumers.Info(reads, sessionID)
		return infoErr == nil && info.Delivered.Consumer >= 1
	})
	cancel()
	testwait.Receive(t, "the relay loop to stop after cancellation", done)
	// The held frame is still pending, acknowledged by nobody; a loop that acknowledged it would
	// have advanced the consumer's ack floor past it.
	requireStillPending(t, rig.consumers, sessionID, seq)
}

// N2/N6: two re-marks of one session, the second asked while the first is in flight, never run at
// once, so noteRepositoryGap's read and write cannot interleave and leave the in-memory mark and
// the entry's mark diverged, which would send the session a second, redundant gap notice. The two
// naks are driven through onReply, which hands each nak'd gap-marked frame's re-mark to scheduleReMark;
// scheduleReMark holds one in flight per session and folds a re-mark asked meanwhile into a single
// further run after it. The second re-mark's folding is read from reMarkAgain under reMarkMu, not
// waited out on a clock. Control: with onReply's call site reverted to a plain `go m.reMark`,
// scheduleReMark is never reached, reMarking is never set, and the first check fails.
func TestTwoReMarksOfOneSessionDoNotRunAtOnce(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test")}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	relays.reMark = func(string) {
		entered <- struct{}{}
		<-release
	}
	const sessionID = "ses_remark_serial"
	frameFor := func(token string) {
		run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
		frame := &relayFrame{run: run, acker: &countingAcker{}, sentAt: time.Now(), delivered: 1, gapMark: "a-gap-mark"}
		relays.framesMu.Lock()
		relays.frames[token] = frame
		run.outstanding[token] = frame
		relays.framesMu.Unlock()
	}
	nak := func(token string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + token, Data: []byte(relayReplyNak)})
	}
	frameFor("TOKENOFTHEFIRSTREMARKFRAME01")
	frameFor("TOKENOFTHESECONDREMARKFRAME1")
	unblock := sync.OnceFunc(func() { close(release) })
	// The cleanup releases the re-marks and then joins the goroutine scheduleReMark runs them on,
	// which clears the session's in-flight mark as it returns, so neither re-mark outlives an exit of
	// the row. unblock closes release once, whether the row, which lets the first re-mark finish
	// with it, or this cleanup calls it first.
	t.Cleanup(func() {
		unblock()
		testwait.Until(t, "the session's re-marks to finish once released", func() (string, bool) {
			relays.reMarkMu.Lock()
			defer relays.reMarkMu.Unlock()
			if relays.reMarking[sessionID] {
				return "a re-mark is still in flight", false
			}
			return "", true
		})
	})
	// The first nak: onReply hands the re-mark to scheduleReMark, whose run blocks on release here.
	// onReply itself returns at once, so this call does not block.
	nak("TOKENOFTHEFIRSTREMARKFRAME01")
	testwait.Receive(t, "the first re-mark to start", entered)
	// The second nak of the same session while the first re-mark is in flight: scheduleReMark folds
	// it into reMarkAgain rather than running it at once.
	nak("TOKENOFTHESECONDREMARKFRAME1")
	relays.reMarkMu.Lock()
	running, folded := relays.reMarking[sessionID], relays.reMarkAgain[sessionID]
	relays.reMarkMu.Unlock()
	if !running {
		t.Fatal("the first re-mark is not tracked in flight: onReply did not run it through scheduleReMark")
	}
	if !folded {
		t.Fatal("the second re-mark was not folded into reMarkAgain: two re-marks of one session could run at once")
	}
	// The folded re-mark runs once the first finishes, so the session's owed mark is not dropped.
	unblock()
	testwait.Receive(t, "the folded re-mark to start after the first finished", entered)
}

// openOwningStreamRegistry connects an owning-stream client and opens a session registry on it,
// both closed when the test ends. name labels the pair's registry failure.
func openOwningStreamRegistry(t *testing.T, name string) (*bus.Client, *session.SessionRegistry) {
	t.Helper()
	client := setupPublishTestClient(t)
	reg, err := session.OpenSessionRegistry(testwait.Context(t), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open %s's registry: %v", name, err)
	}
	t.Cleanup(reg.StopWatch)
	return client, reg
}

// N10: a nak's re-mark whose write fails notes a fresh id in memory, so this listener's next relay
// run still sends it (owedRepositoryGap). The loop has cleared the frame's own mark as sent, and
// noteRepositoryGap notes nothing when its write fails, so without the in-memory note the notice is
// owed nowhere. The write is made to fail by closing the relay's registry connection. Control: with
// the in-memory note removed, the failed re-mark owes nothing.
func TestANakReMarkWhoseWriteFailsStillOwesAFreshMark(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	run := func(sessionID string, failWrite bool) string {
		client, reg := openOwningStreamRegistry(t, sessionID)
		m := &sessionRelays{sessions: reg, logger: logging.New("test")}
		if err := reg.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		mark, err := m.noteRepositoryGap(ctx, sessionID)
		if err != nil {
			t.Fatalf("the loop's mark for %s: %v", sessionID, err)
		}
		// The loop publishes frame F carrying the mark, then clears it as sent.
		m.repositoryGapSent(ctx, sessionID, mark)
		if failWrite {
			bustest.Close(t, client) // the re-mark's KV write now fails
		}
		m.reMarkWithheldGap(sessionID) // F is nak'd: the re-mark
		return m.owedRepositoryGap(sessionID)
	}
	if owed := run("ses_remark_ok", false); owed == "" {
		t.Fatal("CONTROL: a working re-mark owed no mark; the row cannot tell")
	}
	if owed := run("ses_remark_fail", true); owed == "" {
		t.Error("a re-mark whose write failed owes no mark, though its next run should send a fresh one it noted")
	}
}

// The repository-gap-sent residue (the failing-write cell of the re-mark matrix, beside
// TestANakReMarkWhoseWriteFailsStillOwesAFreshMark):
// frame F carried mark X; F is nak'd and its re-mark runs before the relay loop's clear of X, and
// the re-mark's write fails, so it notes a fresh mark Y in this process alone
// (reMarkWithheldGap). The loop's clear then runs with the bus answering again: repositoryGapSent
// forgets only the mark the frame carried, so Y stays owed in memory and the next frame this run
// sends carries it, while X is cleared from the entry. The failing write is the re-mark's registry
// on a closed connection; the clear runs on the relay's working registry. Control: the same steps
// with the re-mark's write working keep a mark owed on the entry too.
func TestARepositoryGapSentForgetsOnlyTheMarkTheFrameCarried(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, reader := openOwningStreamRegistry(t, "reader")
	run := func(sessionID string, failWrite bool) (owed, stored, mark string) {
		_, reg := openOwningStreamRegistry(t, sessionID)
		failingClient, failing := openOwningStreamRegistry(t, sessionID+"-failing")
		m := &sessionRelays{sessions: reg, logger: logging.New("test")}
		if err := reg.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		mark, err := m.noteRepositoryGap(ctx, sessionID)
		if err != nil {
			t.Fatalf("the loop's mark: %v", err)
		}
		testwait.Eventually(t, "the relay's cache to show the loop's mark", func() bool {
			entry, _ := reg.Lookup(sessionID)
			return entry.RepositoryGap == mark
		})
		if failWrite {
			bustest.Close(t, failingClient)
			m.sessions = failing
		}
		m.reMarkWithheldGap(sessionID)
		m.sessions = reg
		m.repositoryGapSent(ctx, sessionID, mark)
		got, _, err := reader.StoredByWriter(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s: %v", sessionID, err)
		}
		testwait.Eventually(t, "the relay's cache to show the stored mark", func() bool {
			entry, _ := reg.Lookup(sessionID)
			return entry.RepositoryGap == got.RepositoryGap
		})
		return m.owedRepositoryGap(sessionID), got.RepositoryGap, mark
	}
	// Control, the write working: the re-mark's fresh mark reaches the entry, so a mark is owed both
	// in memory and on the entry.
	if owed, stored, _ := run("ses_gap_sent_ok", false); owed == "" || stored == "" {
		t.Fatalf("CONTROL: a working re-mark before the loop's clear kept no mark (owed=%q stored=%q)", owed, stored)
	}
	// The failing write: X is cleared from the entry (stored empty), and the fresh mark Y, distinct
	// from X, is owed in memory alone for the next frame this run sends.
	owed, stored, mark := run("ses_gap_sent_fail", true)
	t.Logf("failed re-mark before the loop's clear: owed=%q stored=%q mark=%q", owed, stored, mark)
	if owed == "" || owed == mark || stored != "" {
		t.Errorf("a failed re-mark did not leave a fresh mark owed in memory alone: owed=%q mark=%q stored=%q (want owed non-empty and != mark, stored empty)", owed, mark, stored)
	}
}
