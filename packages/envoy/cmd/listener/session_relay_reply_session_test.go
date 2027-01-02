package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const relayRefusedReplyLine = "session relay refused a reply naming another session than the one its frame was sent to; the frame is unchanged"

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

func (s *sessionUser) entry() string {
	grant, err := natsgrant.Session(s.id)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("{ nkey: %q, permissions: %s }", s.public, grantPermissions(grant))
}

var storeWords = natslayout.StoreAccountWords()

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

func (s *sessionUser) refusals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.refused)
}

func startGrantServer(t *testing.T, entries ...string) (string, string) {
	t.Helper()
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    %s
  ]
}
`, strings.Join(entries, "\n    "))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return uri, asListenerUser(t, uri)
}

func startSessionGrantHub(t *testing.T, binary, machineID string, sessions ...*sessionUser) (string, string, *listenerProcess) {
	t.Helper()
	entries := make([]string, len(sessions))
	for i, user := range sessions {
		entries[i] = user.entry()
	}
	uri, listenerURI := startGrantServer(t, entries...)
	listener := startListenerProcess(t, binary, listenerURI, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	return uri, listenerURI, listener
}

func requireNotAcknowledged(ctx context.Context, t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64, acknowledged func(info *jetstream.ConsumerInfo) string) (*jetstream.ConsumerInfo, error) {
	t.Helper()
	info, err := consumers.Info(ctx, sessionID)
	if errors.Is(err, bus.ErrSessionConsumerNotFound) {
		return nil, nil
	}
	if err != nil {
		if testwait.PastGiveUp(ctx) {
			return nil, err
		}
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.AckFloor.Stream >= seq {
		t.Fatal(acknowledged(info))
	}
	return info, nil
}

func requireStillPending(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	last := "no read of the consumer answered"
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold the frame at seq %d for an ack", sessionID, seq), func() (string, bool) {
		info, gaveUp := requireNotAcknowledged(ctx, t, consumers, sessionID, seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("the consumer of %s has %d pending ack, ack floor %d; want the frame at seq %d still pending, acknowledged by nobody",
				sessionID, info.NumAckPending, info.AckFloor.Stream, seq)
		})
		switch {
		case gaveUp != nil:
			return fmt.Sprintf("%s; the next read of the consumer had no answer by the give-up: %v", last, gaveUp), false
		case info == nil:
			last = "no consumer yet"
			return last, false
		}
		last = fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream)
		return last, info.NumAckPending == 1
	})
}

func endsARelayRunOf(line, sessionID string) bool {
	if strings.Contains(line, `"msg":"session relays follow the durable binding"`) {
		return strings.Contains(line, `"relaying":false`)
	}
	if !strings.Contains(line, `"session_id":"`+sessionID+`"`) {
		return false
	}
	for _, message := range []string{
		`"msg":"session relay lost its NATS connection`,
		`"msg":"session relay pull ended; restarting at the ack floor"`,
		`"msg":"session relay could not publish a frame; restarting at the ack floor"`,
	} {
		if strings.Contains(line, message) {
			return true
		}
	}
	return strings.Contains(line, `"msg":"session relay stopped; `) && !strings.Contains(line, `"reason":"new_epoch"`)
}

func TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t *testing.T) {
	t.Parallel()
	testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t, false)
}

func TestAnotherSessionsDoneStillDeliversAfterALateFrameFromThePreviousEpoch(t *testing.T) {
	t.Parallel()
	testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t, true)
}

func testAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t *testing.T, lateFrame bool) {
	t.Helper()
	s1, s2 := newSessionUser(t, "ses_one_"), newSessionUser(t, "ses_two_")
	uri, listenerURI, listener := startSessionGrantHub(t, heldSessionWaitsListenerBinary(t), "relay-reply-sessions", s1, s2)
	consumers := observeConsumers(t, listenerURI)
	publisher := connectPublisher(t, listenerURI)
	one := startSessionStandInOn(t, s1.connect(t, uri), s1.id, answerDone)
	var holdFrame atomic.Bool
	frameHeld, releaseFrame := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFrame) }) }
	var lateReply string
	two := startSessionStandInOn(t, s2.connect(t, uri), s2.id, func(frame relayedFrame) []string {
		if holdFrame.CompareAndSwap(true, false) {
			lateReply = frame.msg.Reply
			close(frameHeld)
			<-releaseFrame
		}
		return []string{bus.RelayReplyReceived}
	})
	t.Cleanup(release)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s1.id, "epoch-1"))
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-1"))

	publish(t, publisher, newEnvelope("agent", contracts.LegacyAgentSubject(s1.id), "for one"))
	ownFrame := one.receive(t, 1)[0]
	awaitAcked(t, consumers, s1.id, ownFrame.seq)
	held := newEnvelope("agent", contracts.LegacyAgentSubject(s2.id), "for two")
	publish(t, publisher, held)
	heldFrame := two.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{heldFrame}, held)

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

	refusedSubject := heldFrame.msg.Reply
	one.reply(heldFrame, bus.RelayReplyDone)
	ctx := testwait.Context(t)
	testwait.Until(t, "the server to refuse s1's done on "+refusedSubject, func() ([]string, bool) {
		refusals := s1.refusals()
		if slices.Contains(refusals, refusedSubject) {
			return refusals, true
		}
		_, gaveUp := requireNotAcknowledged(ctx, t, consumers, s2.id, heldFrame.seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("s1's done on s2's reply subject %s acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				refusedSubject, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		})
		if gaveUp != nil {
			t.Logf("the read of s2's consumer at the give-up had no answer: %v", gaveUp)
		}
		return refusals, false
	})
	forge := func(frame relayedFrame) string {
		forged := frame.listener() + "." + s1.id + "." + token(frame)
		one.reply(relayedFrame{msg: &natsgo.Msg{Reply: forged}}, bus.RelayReplyDone)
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
		_, gaveUp := requireNotAcknowledged(ctx, t, consumers, s2.id, heldFrame.seq, func(info *jetstream.ConsumerInfo) string {
			return fmt.Sprintf("s1's done on %s, its own prefix carrying s2's frame token, acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				forged, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		})
		if gaveUp != nil {
			return fmt.Sprintf("the last forgery %s; the next read of s2's consumer had no answer by the give-up: %v; the listener's output: %s", forged, gaveUp, output), false
		}
		if next := newest(heldFrame); next.msg != heldFrame.msg {
			heldFrame = next
			forged = forge(heldFrame)
		}
		return "the last forgery " + forged + "; the listener's output: " + output, false
	})
	if lateFrame {
		holdFrame.Store(true)
		before := len(listener.Output.String())
		if err := deleteStoredConsumer(t, publisher.Conn, fixedConsumerName(t, s2.id)); err != nil {
			t.Fatalf("delete the consumer of %s: %v", s2.id, err)
		}
		missingLine := []string{`"msg":"` + relayFoundNoConsumer + `"`, `"session_id":"` + s2.id + `"`}
		testwait.Until(t, "the relay to find the consumer of "+s2.id+" deleted", func() (string, bool) {
			output := listener.Output.String()[before:]
			for line := range strings.SplitSeq(output, "\n") {
				if !slices.ContainsFunc(missingLine, func(field string) bool { return !strings.Contains(line, field) }) {
					return line, true
				}
			}
			return output, false
		})
		registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-1"))
		testwait.Receive(t, "an epoch-1 frame held before the stand-in queues it", frameHeld)
	}
	requireStillPending(t, consumers, s2.id, heldFrame.seq)
	awaitSessionConsumerStored(t, publisher.Conn, s2.id)

	awaitSessionConsumerStored(t, publisher.Conn, s2.id)
	newest(heldFrame)
	registered := len(listener.Output.String())
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-2"))
	if lateFrame {
		testwait.Until(t, "the listener to log new_epoch for "+s2.id, func() (string, bool) {
			output := listener.Output.String()
			for line := range strings.SplitSeq(output, "\n") {
				if strings.Contains(line, `"session_id":"`+s2.id+`"`) && strings.Contains(line, `"reason":"new_epoch"`) {
					return line, true
				}
			}
			return output, false
		})
		release()
	}
	again := two.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{again}, held)
	if lateFrame {
		if again.msg.Reply != lateReply {
			t.Fatalf("the first frame after the listener logged new_epoch for %s carries reply subject %s, want the held epoch-1 frame's reply subject %s", s2.id, again.msg.Reply, lateReply)
		}
		t.Logf("the first frame after the listener logged new_epoch for %s is the held epoch-1 frame, with reply subject %s", s2.id, again.msg.Reply)
	}
	two.reply(again, bus.RelayReplyDone)
	if lateFrame {
		live := two.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{live}, held)
		if live.msg.Reply == lateReply {
			t.Fatalf("the frame of %s received after the held epoch-1 frame carries reply subject %s, the held epoch-1 frame's reply subject %s; want the epoch-2 frame under a new token",
				s2.id, live.msg.Reply, lateReply)
		}
		two.reply(live, bus.RelayReplyDone)
	}
	runEnds := func() string {
		var ends []string
		for line := range strings.SplitSeq(listener.Output.String()[registered:], "\n") {
			if endsARelayRunOf(line, s2.id) {
				ends = append(ends, line)
			}
		}
		if len(ends) == 0 {
			return "the listener's output after the epoch-2 registration holds no line that ends or restarts a run of " + s2.id
		}
		return "the listener's lines after the epoch-2 registration that end or restart a run of " + s2.id + ":\n" + strings.Join(ends, "\n")
	}
	last := "no read of the consumer answered"
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold 0 pending ack with everything through %d acked", s2.id, heldFrame.seq), func() (string, bool) {
		info, err := consumers.Info(ctx, s2.id)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			last = "no consumer yet"
			return last + "; " + runEnds(), false
		}
		if err != nil {
			if testwait.PastGiveUp(ctx) {
				return fmt.Sprintf("%s; the next read of the consumer had no answer by the give-up: %v; %s", last, err, runEnds()), false
			}
			t.Fatalf("read the consumer of %s: %v", s2.id, err)
		}
		last = fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream)
		if info.NumAckPending == 0 && info.AckFloor.Stream >= heldFrame.seq {
			return last, true
		}
		return last + "; " + runEnds(), false
	})

	if got := s1.refusals(); !slices.Equal(got, []string{refusedSubject}) {
		t.Fatalf("the server refused s1 publishes to %v, want only s2's reply subject %s", got, refusedSubject)
	}
	if got := s2.refusals(); len(got) != 0 {
		t.Fatalf("the server refused s2 publishes to %v, want none: its replies are under its own prefix", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionOnItsOwnGrantAnswersItsFramesAndTheConnectionProbe(t *testing.T) {
	t.Parallel()
	s1 := newSessionUser(t, "ses_own_grant_")
	uri, listenerURI, listener := startSessionGrantHub(t, cmdtest.Build(t, "envoy-listener"), "relay-own-grant", s1)
	consumers := observeConsumers(t, listenerURI)
	publisher := connectPublisher(t, listenerURI)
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

type countingAcker struct {
	acks, inProgress, naks atomic.Int32
}

func (a *countingAcker) Ack() error                       { a.acks.Add(1); return nil }
func (a *countingAcker) InProgress() error                { a.inProgress.Add(1); return nil }
func (a *countingAcker) NakWithDelay(time.Duration) error { a.naks.Add(1); return nil }

func TestAReplyNamingAnotherSessionMovesNoFrame(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	fake := clocktest.New(time.Unix(0, 0))
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs), clock: fake, term: endlessTerm()}
	run := &relayRun{sessionID: "ses_two", outstanding: map[string]*relayFrame{}}
	acker := &countingAcker{}
	const token = "TOKENOFTHEFRAMEOFSESTWO234"
	frame := &relayFrame{run: run, acker: acker, sentAt: fake.Now(), delivered: 1, whole: &relayToken{}}
	relays.frames[token] = frame
	run.outstanding[token] = frame
	forge := func(word string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_one." + token, Data: []byte(word)})
	}

	words := []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak}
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
	forge(bus.RelayReplyDone)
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

	relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_two." + token, Data: []byte(bus.RelayReplyDone)})
	testwait.Returns(t, "the acknowledgement of the frame's own session's done to end", relays.lines.Wait)
	if acker.acks.Load() != 1 || relays.frames[token] != nil || run.outstanding[token] != nil || !run.answered.Load() {
		t.Fatalf("the frame's own session's done: %d acks, frame still awaited %t, run answered %t; want one ack and the frame ended",
			acker.acks.Load(), relays.frames[token] != nil, run.answered.Load())
	}
}

func TestAReplyWithATokenPastItsSessionIDMovesNoFrameAndLogsNothing(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs), term: endlessTerm()}
	run := &relayRun{sessionID: "ses_two", outstanding: map[string]*relayFrame{}}
	acker := &countingAcker{}
	const token = "TOKENOFTHEFRAMEOFSESTWO234"
	frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1, whole: &relayToken{}}
	relays.frames[token] = frame
	run.outstanding[token] = frame

	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak} {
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

	relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_three." + token, Data: []byte(bus.RelayReplyDone)})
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

func TestANakGapReMarkRunsOffTheReceiptCallback(t *testing.T) {
	t.Parallel()
	frameFor := func(relays *sessionRelays, sessionID, token, gapMark string) *countingAcker {
		run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
		acker := &countingAcker{}
		frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1, gapMark: gapMark, whole: &relayToken{}}
		relays.framesMu.Lock()
		relays.frames[token] = frame
		run.outstanding[token] = frame
		relays.framesMu.Unlock()
		return acker
	}
	nak := func(relays *sessionRelays, sessionID, token string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + token, Data: []byte(bus.RelayReplyNak)})
	}

	t.Run("a slow re-mark does not block another session's receipt", func(t *testing.T) {
		relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm()}
		started, release := make(chan struct{}), make(chan struct{})
		relays.reMark = func(string) {
			close(started)
			<-release
		}
		defer close(release)
		frameFor(relays, "ses_slow", "TOKENOFTHESLOWSESSIONSFRAME1", "a-gap-mark")
		otherAcker := frameFor(relays, "ses_other", "TOKENOFTHEOTHERSESSIONFRAME2", "")

		naked := make(chan struct{})
		go func() {
			nak(relays, "ses_slow", "TOKENOFTHESLOWSESSIONSFRAME1")
			close(naked)
		}()
		testwait.Receive(t, "onReply to return without waiting for the gap re-mark", naked)
		testwait.Receive(t, "the gap re-mark to start", started)
		done := make(chan struct{})
		go func() {
			relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + "ses_other.TOKENOFTHEOTHERSESSIONFRAME2", Data: []byte(bus.RelayReplyDone)})
			close(done)
		}()
		testwait.Receive(t, "the other session's receipt to finish while the re-mark is held", done)
		testwait.Returns(t, "the acknowledgement of the other session's done to end while the re-mark is held", relays.lines.Wait)
		if otherAcker.acks.Load() != 1 {
			t.Fatalf("the other session's done acked %d times while the re-mark blocked, want 1", otherAcker.acks.Load())
		}
	})

	t.Run("a re-mark runs only for a nak carrying a gap mark", func(t *testing.T) {
		relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm()}
		var reMarked []string
		relays.reMark = func(sessionID string) {
			relays.reMarkMu.Lock()
			reMarked = append(reMarked, sessionID)
			relays.reMarkMu.Unlock()
		}
		frameFor(relays, "ses_plain", "TOKENOFAPLAINSESSIONFRAME001", "")
		nak(relays, "ses_plain", "TOKENOFAPLAINSESSIONFRAME001")
		relays.reMarkMu.Lock()
		plainScheduled, plainCalls := relays.reMarking["ses_plain"], len(reMarked)
		relays.reMarkMu.Unlock()
		if plainScheduled || plainCalls != 0 {
			t.Fatalf("a nak with no gap mark scheduled a re-mark (%t) or called it (%d), want neither", plainScheduled, plainCalls)
		}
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

type heldAnswerCreate struct {
	natsgo.KeyValue
	key            string
	began, release chan struct{}
	once           *sync.Once
}

func (kv heldAnswerCreate) Create(key string, value []byte) (uint64, error) {
	if key == kv.key {
		kv.once.Do(func() { close(kv.began) })
		<-kv.release
	}
	return kv.KeyValue.Create(key, value)
}

type orderedAcker struct {
	name  string
	acked chan<- string
}

func (a orderedAcker) Ack() error                       { a.acked <- a.name; return nil }
func (a orderedAcker) InProgress() error                { return nil }
func (a orderedAcker) NakWithDelay(time.Duration) error { return nil }

func TestADoneWaitsOnlyForItsOwnSessionsEarlierLedgerWrites(t *testing.T) {
	t.Parallel()
	state := leaseBucket(t)
	held := heldAnswerCreate{KeyValue: state.Legacy(), began: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	release := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(release)
	ledger := dedupe.NewKV(func() bus.KeyValue { return bus.NewKeyValue(held, state.WatchHandle(), state.Streams()) },
		dedupe.KVConfig{Durable: bus.ListenerDurable("test-machine"), Boot: "0123456789abcdef", TakeoverAfter: time.Hour})
	held.key = ledger.Key(relayAnswerKey("test-stream", 1, time.Time{}), "ses_slow")
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm(),
		cfg: listenerDeliveryHandlerConfig{ledger: ledger}}
	acked := make(chan string, 3)
	slow := &relayRun{sessionID: "ses_slow", outstanding: map[string]*relayFrame{}}
	other := &relayRun{sessionID: "ses_other", outstanding: map[string]*relayFrame{}}
	var replies []string
	for _, f := range []struct {
		run  *relayRun
		name string
		seq  uint64
	}{{slow, "first", 1}, {slow, "second", 2}, {other, "other", 1}} {
		token := "TOKENOFTHE" + strings.ToUpper(f.name) + "LEDGERFRAME"
		frame := &relayFrame{run: f.run, acker: orderedAcker{name: f.name, acked: acked}, sentAt: time.Now(), delivered: 1, streamID: "test-stream", streamSeq: f.seq}
		relays.frames[token] = frame
		f.run.outstanding[token] = frame
		replies = append(replies, relays.replyPrefix+f.run.sessionID+"."+token)
	}
	go func() {
		for _, subject := range replies {
			relays.onReply(&natsgo.Msg{Subject: subject, Data: []byte(bus.RelayReplyDone)})
		}
	}()
	testwait.Receive(t, "ses_slow's first ledger write to begin", held.began)
	if got := testwait.Receive(t, "ses_other's done to be acknowledged while ses_slow's first ledger write is held", acked); got != "other" {
		t.Fatalf("the %s frame was acknowledged while ses_slow's first ledger write was held, want ses_other's alone", got)
	}
	if testwait.Holds(200*time.Millisecond, 10*time.Millisecond, func() bool { return len(acked) > 0 }) {
		t.Fatalf("the %s frame was acknowledged while ses_slow's first ledger write was held, want ses_other's alone", <-acked)
	}
	release()
	for _, want := range []string{"first", "second"} {
		if got := testwait.Receive(t, "ses_slow's acknowledgements once its first ledger write ended", acked); got != want {
			t.Fatalf("ses_slow's %s frame was acknowledged when its %s frame was due: a later done overtook an earlier one", got, want)
		}
	}
}

type heldAck struct {
	bus.SessionAcker
	began, release, acked chan struct{}
}

func (a heldAck) Ack() error {
	close(a.began)
	<-a.release
	defer close(a.acked)
	return ackAnswered(a.SessionAcker)
}

func TestARunsHandOverEndsOnlyOnceItsDoneIsAcknowledged(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := "ses_hand_over_after_ack_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, stored)
	held := heldAck{began: make(chan struct{}), release: make(chan struct{}), acked: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(letGo)
	withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) {
		held.SessionAcker = frame.acker
		frame.acker = held
	})
	standIn.reply(frames[0], bus.RelayReplyDone)
	testwait.Receive(t, "the done's acknowledgement to begin", held.began)
	entry, err := rig.harness.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	entry.MachineID = "another-machine"
	if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("move %s to another machine: %v", sessionID, err)
	}
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return strings.Contains(rig.harness.logs.String(), "session relay stopped;") }) {
		t.Fatal("the run's hand-over ended while its done's acknowledgement was held, want it to end only once the done is acknowledged")
	}
	letGo()
	awaitLogLine(t, rig, "session relay stopped;")
	select {
	case <-held.acked:
	default:
		t.Fatal("the run's hand-over line was written before its done's acknowledgement returned")
	}
}

func TestARunsHandOverEndsAtItsBoundWhileItsDoneIsStillBeingAcknowledged(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_hand_over_ack_bound_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, stored)
	held := heldAck{began: make(chan struct{}), release: make(chan struct{}), acked: make(chan struct{})}
	t.Cleanup(sync.OnceFunc(func() { close(held.release) }))
	withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) {
		held.SessionAcker = frame.acker
		frame.acker = held
	})
	standIn.reply(frames[0], bus.RelayReplyDone)
	testwait.Receive(t, "the done's acknowledgement to begin", held.began)
	bound := fake.Now().Add(relayHandOverDoneAcksWait)
	entry, err := rig.harness.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	entry.MachineID = "another-machine"
	if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("move %s to another machine: %v", sessionID, err)
	}
	fake.AwaitArmedAt(t, "the hand-over's bound on its done's acknowledgement", bound)
	fake.Advance(relayHandOverDoneAcksWait)
	awaitLogLine(t, rig, "session relay stopped;")
	rig.requireOneLogLine(t, "WARN", relayHandOverDonesUnacked, sessionID, nil)
	select {
	case <-held.acked:
		t.Fatal("the done's acknowledgement returned while the test held it")
	default:
	}
}

type failingLedgerKV struct {
	natsgo.KeyValue
	err error
}

func (kv failingLedgerKV) Create(string, []byte) (uint64, error)    { return 0, kv.err }
func (kv failingLedgerKV) Get(string) (natsgo.KeyValueEntry, error) { return nil, kv.err }

func TestALedgerThatFailsLeavesTheMessageToTheConsumerAndSaysWhy(t *testing.T) {
	t.Parallel()
	state := leaseBucket(t)
	ledgerOver := func(kv natsgo.KeyValue) *dedupe.KV {
		return dedupe.NewKV(func() bus.KeyValue { return bus.NewKeyValue(kv, state.WatchHandle(), state.Streams()) },
			dedupe.KVConfig{Durable: bus.ListenerDurable("test-machine"), Boot: "0123456789abcdef", TakeoverAfter: time.Hour})
	}
	failing, working := ledgerOver(failingLedgerKV{KeyValue: state.Legacy(), err: natsgo.ErrTimeout}), ledgerOver(state.Legacy())
	sessionID := "ses_ledger_" + id.New()
	var logs logtest.Buffer
	relaysOver := func(ledger *dedupe.KV) *sessionRelays {
		return &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs), term: endlessTerm(),
			cfg: listenerDeliveryHandlerConfig{ledger: ledger}}
	}
	run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
	logged := func(t *testing.T, line, level string, seq uint64) {
		t.Helper()
		if found := linesIn(logs.String(), line, map[string]any{"level": level, "session_id": sessionID, "stream_seq": float64(seq)}); len(found) != 1 {
			t.Fatalf("the relay wrote %d %s lines %q for message %d, want 1:\n%s", len(found), level, line, seq, logs.String())
		}
	}
	repeated := func(t *testing.T, ledger *dedupe.KV, seq uint64, acker bus.SessionAcker) bool {
		t.Helper()
		relays := relaysOver(ledger)
		return relays.answeredBefore(run, relays.messageHeld(run, "test-stream", seq), bus.SessionMessage{StreamSeq: seq, Delivered: 2, SessionAcker: acker}, bus.SessionConsumerStart{}, nil)
	}

	t.Run("a done the ledger refuses is acknowledged all the same", func(t *testing.T) {
		relays, acker := relaysOver(failing), &countingAcker{}
		const token = "TOKENOFTHEREFUSEDLEDGERFRAME"
		frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1, streamID: "test-stream", streamSeq: 1}
		relays.frames[token], run.outstanding[token] = frame, frame
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + token, Data: []byte(bus.RelayReplyDone)})
		testwait.Returns(t, "the done's ledger write and acknowledgement", relays.lines.Wait)
		if acker.acks.Load() != 1 {
			t.Fatalf("the done whose ledger write was refused was acknowledged %d times, want once", acker.acks.Load())
		}
		logged(t, relayAnswerNotRecordedLine, "WARN", 1)
	})
	t.Run("a repeat the ledger cannot read goes to the session again", func(t *testing.T) {
		acker := &countingAcker{}
		if repeated(t, failing, 2, acker) || acker.acks.Load() != 0 {
			t.Fatalf("a repeat whose ledger read failed was taken as answered, or acknowledged %d times; want it handed to the session", acker.acks.Load())
		}
		logged(t, relayAnswerUnreadLine, "WARN", 2)
	})
	t.Run("a repeat whose ledger record is not JSON goes to the session again", func(t *testing.T) {
		if _, err := state.Put(working.Key(relayAnswerKey("test-stream", 3, time.Time{}), sessionID), []byte("not json")); err != nil {
			t.Fatalf("write a record that is not JSON: %v", err)
		}
		acker := &countingAcker{}
		if repeated(t, working, 3, acker) || acker.acks.Load() != 0 {
			t.Fatalf("a repeat whose ledger record is not JSON was taken as answered, or acknowledged %d times; want it handed to the session", acker.acks.Load())
		}
		logged(t, relayAnswerUnreadLine, "WARN", 3)
	})
	t.Run("an answered repeat whose acknowledgement fails is not handed again and is a warning", func(t *testing.T) {
		if err := working.Answered(relayAnswerKey("test-stream", 4, time.Time{}), sessionID); err != nil {
			t.Fatalf("Answered: %v", err)
		}
		acker := &failingAcker{}
		if !repeated(t, working, 4, acker) || acker.acks.Load() != 1 {
			t.Fatalf("an answered repeat was handed to the session again, or acknowledged %d times; want it acknowledged once and not handed again", acker.acks.Load())
		}
		logged(t, relayAnsweredBeforeUnacked, "WARN", 4)
		if found := linesIn(logs.String(), relayAnsweredBeforeLine, map[string]any{"session_id": sessionID}); len(found) != 0 {
			t.Fatalf("the relay wrote the acknowledged line for a repeat whose acknowledgement failed: %v", found)
		}
	})
}

func TestAWithheldDoneIsNotTakenAsAnsweredByALaterRelay(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	ledger := testDeliveryLedger(t, conn, "test-machine", "0123456789abcdef")
	sessionID := "ses_withheld_" + id.New()
	record := &relayRecord{sessionID: sessionID, expiry: relayExpiry{streamID: "test-stream", progress: &session.ExpiryProgress{}}}
	relays := &sessionRelays{replyPrefix: bus.RelayReplyPrefix, frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm(),
		records: map[*relayRecord]struct{}{record: {}}, cfg: listenerDeliveryHandlerConfig{ledger: ledger}}
	run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}, relay: record}
	for _, row := range []struct {
		name     string
		withheld bool
		seq      uint64
		token    string
	}{
		{"withheld", true, 1, "TOKENOFAWITHHELDLEDGERFRAME1"},
		{"shown", false, 2, "TOKENOFASHOWNDONELEDGERFRAME"},
	} {
		t.Run(row.name, func(t *testing.T) {
			acker, repeat := &countingAcker{}, &countingAcker{}
			frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1, streamID: "test-stream", streamSeq: row.seq}
			relays.frames[row.token], run.outstanding[row.token] = frame, frame
			reply := &natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + row.token, Data: []byte(bus.RelayReplyDone), Header: natsgo.Header{}}
			if row.withheld {
				reply.Header.Set(relayHeaderWithheld, "true")
			}
			relays.onReply(reply)
			testwait.Returns(t, "the done's ledger write and acknowledgement", relays.lines.Wait)
			record.expiry.progress.Take(session.ExpiryCandidate{StreamID: "test-stream", Sequence: row.seq}, 2)
			again := relays.answeredBefore(run, relays.messageHeld(run, "test-stream", row.seq), bus.SessionMessage{StreamSeq: row.seq, ConsumerSeq: 2, Delivered: 2, SessionAcker: repeat}, bus.SessionConsumerStart{}, nil)
			waits := relays.expiryWaits(sessionID, session.ExpiryKey{StreamID: "test-stream", Sequence: row.seq})
			if acker.acks.Load() != 1 || again == row.withheld || repeat.acks.Load() != map[bool]int32{true: 0, false: 1}[row.withheld] || waits != row.withheld {
				t.Fatalf("the done was acknowledged %d times; its repeat was taken as answered %t, acknowledged %d times and waits in the relay's expiry progress %t; want one acknowledgement, and the repeat answered, acknowledged and let go only for a done that was not withheld",
					acker.acks.Load(), again, repeat.acks.Load(), waits)
			}
		})
	}
}

func frameStoredAt(t *testing.T, frame relayedFrame) time.Time {
	t.Helper()
	storedAt, err := time.Parse(time.RFC3339Nano, frame.msg.Header.Get(bus.RelayHeaderStoredAt))
	if err != nil {
		t.Fatalf("the frame at %d carries %s %q: %v", frame.seq, bus.RelayHeaderStoredAt, frame.msg.Header.Get(bus.RelayHeaderStoredAt), err)
	}
	return storedAt
}

func forgetAnswers(t *testing.T, rig *relayRig, sessionID string, frames ...relayedFrame) {
	t.Helper()
	if len(frames) == 0 {
		return
	}
	ledger := rig.relays.answerLedger()
	state, err := openListenerState(t.Context(), rig.harness.client.Conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	forgotten := map[string]bool{}
	for _, frame := range frames {
		answerKey := relayAnswerKey(frame.msg.Header.Get(bus.RelayHeaderStreamID), frame.seq, frameStoredAt(t, frame))
		if forgotten[answerKey] {
			continue
		}
		forgotten[answerKey] = true
		testwait.Until(t, fmt.Sprintf("the delivery ledger to hold %s's answer to message %d", sessionID, frame.seq), func() (error, bool) {
			held, err := ledger.WasAnswered(answerKey, sessionID)
			return err, held
		})
		if err := state.Legacy().Delete(ledger.Key(answerKey, sessionID)); err != nil {
			t.Fatalf("remove from the delivery ledger %s's answer to message %d: %v", sessionID, frame.seq, err)
		}
		if held, err := ledger.WasAnswered(answerKey, sessionID); held || err != nil {
			t.Fatalf("the delivery ledger still holds %s's answer to message %d: %t, %v", sessionID, frame.seq, held, err)
		}
	}
}

func consumerAcks(t *testing.T, url, sessionID string) *natsgo.Subscription {
	t.Helper()
	watcher := testnats.Connect(t, url)
	acks, err := watcher.SubscribeSync("$JS.ACK." + bus.Stream + "." + fixedConsumerName(t, sessionID) + ".>")
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgements: %v", sessionID, err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the acknowledgement watcher: %v", err)
	}
	return acks
}

func nextAck(t *testing.T, acks *natsgo.Subscription, seq, delivered uint64) (answer ackRecord, reply string) {
	t.Helper()
	for {
		msg, err := acks.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the answer to delivery %d of message %d: %v", delivered, seq, err)
		}
		if answer, ok := readAck(msg); ok && answer.seq == seq && answer.delivered == delivered {
			return answer, msg.Reply
		}
	}
}

func TestARepeatTheLedgerHoldsAnsweredIsAcknowledgedWithTheServersConfirmation(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t, func(m *sessionRelays) { m.nakDelay = 20 * time.Millisecond })
	sessionID := "ses_ledger_repeat_sync_" + id.New()
	acks := consumerAcks(t, rig.url, sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	if err := rig.relays.answerLedger().Answered(relayAnswerKey(frame.msg.Header.Get(bus.RelayHeaderStreamID), seq, frameStoredAt(t, frame)), sessionID); err != nil {
		t.Fatalf("record in the ledger that %s answered message %d: %v", sessionID, seq, err)
	}
	standIn.reply(frame, bus.RelayReplyReceived)
	standIn.reply(frame, bus.RelayReplyNak)
	if answer, reply := nextAck(t, acks, seq, 2); !answer.acknowledged() || reply == "" {
		t.Fatalf("the relay sent %s with reply subject %q to the repeat the ledger holds answered, want an AckSync: an ACK that asks the server to confirm it", answer, reply)
	}
}

func TestALiveDoneIsAcknowledgedWithTheServersConfirmation(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	sessionID := "ses_live_done_sync_" + id.New()
	acks := consumerAcks(t, rig.url, sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), stored)
	if answer, reply := nextAck(t, acks, seq, 1); !answer.acknowledged() || reply == "" {
		t.Fatalf("the relay sent %s with reply subject %q to the session's done of a live frame, want an AckSync: an ACK that asks the server to confirm it", answer, reply)
	}
}

type heldAnswerRead struct {
	natsgo.KeyValue
	key            *atomic.Pointer[string]
	began, release chan struct{}
	once           *sync.Once
}

func (kv heldAnswerRead) Get(key string) (natsgo.KeyValueEntry, error) {
	if held := kv.key.Load(); held != nil && *held == key {
		kv.once.Do(func() { close(kv.began) })
		<-kv.release
	}
	return kv.KeyValue.Get(key)
}

func TestARelayWhoseTermEndsWhileItReadsTheLedgerLeavesTheAnsweredRepeatUnacknowledged(t *testing.T) {
	t.Parallel()
	state := leaseBucket(t)
	held := heldAnswerRead{KeyValue: state.Legacy(), key: &atomic.Pointer[string]{}, began: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	release := sync.OnceFunc(func() { close(held.release) })
	ledger := dedupe.NewKV(func() bus.KeyValue { return bus.NewKeyValue(held, state.WatchHandle(), state.Streams()) },
		dedupe.KVConfig{Durable: bus.ListenerDurable("test-machine"), Boot: "0123456789abcdef", TakeoverAfter: time.Hour})
	rig := newRelayRigPatient(t, func(m *sessionRelays) { m.nakDelay, m.cfg.ledger = 20*time.Millisecond, ledger })
	t.Cleanup(release)
	sessionID := "ses_ledger_term_end_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	answerKey := relayAnswerKey(frame.msg.Header.Get(bus.RelayHeaderStreamID), seq, frameStoredAt(t, frame))
	if err := ledger.Answered(answerKey, sessionID); err != nil {
		t.Fatalf("record in the ledger that %s answered message %d: %v", sessionID, seq, err)
	}
	ledgerKey := ledger.Key(answerKey, sessionID)
	held.key.Store(&ledgerKey)
	standIn.reply(frame, bus.RelayReplyReceived)
	standIn.reply(frame, bus.RelayReplyNak)
	testwait.Receive(t, "the relay's ledger read for the message's second delivery", held.began)
	rig.relays.clearOwned(nil)
	release()
	waitFor(t, "the relay to settle the repeat it read from the ledger", func() bool {
		logs := rig.harness.logs.String()
		return strings.Contains(logs, relayAnsweredBeforeUnacked) || strings.Contains(logs, relayAnsweredBeforeLine)
	})
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.AckFloor.Stream >= seq || info.NumAckPending != 1 {
		t.Fatalf("the consumer's ack floor is %d with %d messages awaiting an ack, want message %d unacknowledged: the relay's term ended while it read the ledger, so it owns the consumer no more",
			info.AckFloor.Stream, info.NumAckPending, seq)
	}
	rig.requireOneLogLine(t, "WARN", relayAnsweredBeforeUnacked, sessionID, map[string]any{"stream_seq": seq, "error": bus.ErrSessionConsumerBound.Error()})
}

func TestARecreatedConsumersFirstDeliveryOfAMessageTheOneBeforeHandedOutIsReadFromTheLedger(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	ledger := testDeliveryLedger(t, conn, "test-machine", "0123456789abcdef")
	sessionID := "ses_ledger_handed_out_" + id.New()
	relays := &sessionRelays{replyPrefix: bus.RelayReplyPrefix, frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm(),
		cfg: listenerDeliveryHandlerConfig{ledger: ledger}}
	run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
	start := bus.SessionConsumerStart{Created: true, MadeAgain: true, StartSeq: 11, AckFloor: 10, PriorDelivered: 10, HandedOut: 12}
	storedAt := time.Now()
	for _, row := range []struct {
		seq  uint64
		read bool
	}{{12, true}, {13, false}} {
		t.Run(strconv.FormatUint(row.seq, 10), func(t *testing.T) {
			if err := ledger.Answered(relayAnswerKey("test-stream", row.seq, storedAt), sessionID); err != nil {
				t.Fatalf("record in the ledger that %s answered message %d: %v", sessionID, row.seq, err)
			}
			acker := &countingAcker{}
			answered := relays.answeredBefore(run, relays.messageHeld(run, "test-stream", row.seq),
				bus.SessionMessage{StreamSeq: row.seq, StoredAt: storedAt, ConsumerSeq: 1, Delivered: 1, SessionAcker: acker}, start, nil)
			if answered != row.read || acker.acks.Load() != map[bool]int32{true: 1, false: 0}[row.read] {
				t.Fatalf("the first delivery of message %d by a consumer made again after one that delivered through %d and handed out through %d was taken as answered %t and acknowledged %d times; want %t: only a message the one before handed out is read from the ledger",
					row.seq, start.PriorDelivered, start.HandedOut, answered, acker.acks.Load(), row.read)
			}
		})
	}
}

type armedAnswerCreate struct {
	natsgo.KeyValue
	key            *atomic.Pointer[string]
	began, release chan struct{}
	once           *sync.Once
}

func (kv armedAnswerCreate) Create(key string, value []byte) (uint64, error) {
	if held := kv.key.Load(); held != nil && *held == key {
		kv.once.Do(func() { close(kv.began) })
		<-kv.release
	}
	return kv.KeyValue.Create(key, value)
}

func TestAProbesLedgerWriteLeavesTheSessionsDeliveryLockFree(t *testing.T) {
	t.Parallel()
	state := leaseBucket(t)
	held := armedAnswerCreate{KeyValue: state.Legacy(), key: &atomic.Pointer[string]{}, began: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	release := sync.OnceFunc(func() { close(held.release) })
	ledger := dedupe.NewKV(func() bus.KeyValue { return bus.NewKeyValue(held, state.WatchHandle(), state.Streams()) },
		dedupe.KVConfig{Durable: bus.ListenerDurable("test-machine"), Boot: "0123456789abcdef", TakeoverAfter: time.Hour})
	rig, fake := newRelayRigOnFakeClock(t, func(m *sessionRelays) { m.cfg.ledger = ledger })
	t.Cleanup(release)
	sessionID := "ses_probe_ledger_" + id.New()
	standIn, unanswered, _, deadline := pauseSessionRelay(t, rig, fake, sessionID)
	fake.Set(deadline)
	probe := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{probe}, unanswered)
	withHeldRelayFrame(t, rig, probe, func(frame *relayFrame) {
		if !frame.probed {
			t.Fatalf("seq %d came again by a rewind, not by the relay's pause probe", probe.seq)
		}
	})
	answerKey := relayAnswerKey(probe.msg.Header.Get(bus.RelayHeaderStreamID), probe.seq, frameStoredAt(t, probe))
	ledgerKey := ledger.Key(answerKey, sessionID)
	held.key.Store(&ledgerKey)
	standIn.reply(probe, bus.RelayReplyDone)
	testwait.Receive(t, "the probe's ledger write to begin", held.began)
	locked := make(chan struct{})
	go func() {
		rig.relays.delivery.locks.lock(sessionID)()
		close(locked)
	}()
	if _, free := testwait.Within(locked, 5*time.Second); !free {
		t.Fatal("the session's delivery lock stayed held while the probe's ledger write was held, want the write made before the relay takes the lock")
	}
	ackFloor := func() uint64 {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return info.AckFloor.Stream
	}
	if floor := ackFloor(); floor >= probe.seq {
		t.Fatalf("the consumer's ack floor is %d while the probe's ledger write is held, want the probe's message %d unacknowledged", floor, probe.seq)
	}
	release()
	testwait.Eventually(t, "the probe's message to be acknowledged once its ledger write ended", func() bool { return ackFloor() >= probe.seq })
	if answered, err := ledger.WasAnswered(answerKey, sessionID); err != nil || !answered {
		t.Fatalf("the ledger holds the probe's answer: %t (%v), want it answered", answered, err)
	}
}

type timedAcker chan<- time.Time

func (a timedAcker) Ack() error                       { a <- time.Now(); return nil }
func (a timedAcker) InProgress() error                { return nil }
func (a timedAcker) NakWithDelay(time.Duration) error { return nil }

func BenchmarkRelayDoneReply(b *testing.B) {
	for _, kept := range []bool{false, true} {
		b.Run(fmt.Sprintf("ledger=%t", kept), func(b *testing.B) {
			relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("bench", io.Discard), term: endlessTerm()}
			if kept {
				conn := testnats.Connect(b, testnats.URL(b))
				b.Cleanup(conn.Close)
				relays.cfg.ledger = testDeliveryLedger(b, conn, "bench-machine", "0123456789abcdef")
			}
			run := &relayRun{sessionID: "ses_bench_" + id.New(), outstanding: map[string]*relayFrame{}}
			var replied, acked []time.Duration
			for seq := uint64(1); b.Loop(); seq++ {
				token := fmt.Sprintf("TOKENOFABENCHDONE%011d", seq)
				ack := make(chan time.Time, 1)
				frame := &relayFrame{run: run, acker: timedAcker(ack), sentAt: time.Now(), delivered: 1, streamID: "bench-stream", streamSeq: seq}
				relays.framesMu.Lock()
				relays.frames[token], run.outstanding[token] = frame, frame
				relays.framesMu.Unlock()
				began := time.Now()
				relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + run.sessionID + "." + token, Data: []byte(bus.RelayReplyDone)})
				replied = append(replied, time.Since(began))
				acked = append(acked, (<-ack).Sub(began))
			}
			relays.lines.Wait()
			for _, took := range []struct {
				name  string
				times []time.Duration
			}{{"reply", replied}, {"acked", acked}} {
				slices.Sort(took.times)
				b.ReportMetric(float64(took.times[len(took.times)/2].Nanoseconds())/1e3, "p50-"+took.name+"-us")
				b.ReportMetric(float64(took.times[len(took.times)*99/100].Nanoseconds())/1e3, "p99-"+took.name+"-us")
			}
		})
	}
}

func TestTheRelayHoldsANotAdmittedFrameRatherThanAcknowledgingIt(t *testing.T) {
	t.Parallel()
	m := &sessionRelays{repositories: &edgeRepositories{}, delivery: &sessionDelivery{}}
	msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject("ses_unadmitted"), Data: []byte(`{"topic":"notifications.agent.ses_unadmitted"}`)}
	if verdict := m.edgeCheckedWithholds("ses_unadmitted", msg, checkedStoredFrame(t, msg.Subject, msg.Data)); verdict.action != frameHold {
		t.Fatalf("edgeCheckedWithholds for a session this replica admitted no registration of = action %d, reason %q; want it held (frameHold, unacknowledged), not acknowledged away",
			verdict.action, verdict.reason)
	}
}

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

	rig.storeProjects(t, sessionID, "PRIV")
	rig.deps.consumers.admissions.admitUnstored(sessionID, []string{"PRIV"})()
	var once sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() {
			rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(string) bool { return true })
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.relays.relayNATS(ctx, &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}})
	}()
	testwait.Eventually(t, "the relay to pull the held frame", func() bool {
		info, infoErr := rig.consumers.Info(context.Background(), sessionID)
		return infoErr == nil && info.Delivered.Consumer >= 1
	})
	cancel()
	testwait.Receive(t, "the relay loop to stop after cancellation", done)
	requireStillPending(t, rig.consumers, sessionID, seq)
}

func TestTwoReMarksOfOneSessionDoNotRunAtOnce(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: endlessTerm()}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	relays.reMark = func(string) {
		entered <- struct{}{}
		<-release
	}
	const sessionID = "ses_remark_serial"
	frameFor := func(token string) {
		run := &relayRun{sessionID: sessionID, outstanding: map[string]*relayFrame{}}
		frame := &relayFrame{run: run, acker: &countingAcker{}, sentAt: time.Now(), delivered: 1, gapMark: "a-gap-mark", whole: &relayToken{}}
		relays.framesMu.Lock()
		relays.frames[token] = frame
		run.outstanding[token] = frame
		relays.framesMu.Unlock()
	}
	nak := func(token string) {
		relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + sessionID + "." + token, Data: []byte(bus.RelayReplyNak)})
	}
	frameFor("TOKENOFTHEFIRSTREMARKFRAME01")
	frameFor("TOKENOFTHESECONDREMARKFRAME1")
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	nak("TOKENOFTHEFIRSTREMARKFRAME01")
	testwait.Receive(t, "the first re-mark to start", entered)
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
	unblock()
	testwait.Receive(t, "the folded re-mark to start after the first finished", entered)
}

func TestANakReMarkBeforeTheLoopsClearKeepsTheGapNotice(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	m := &sessionRelays{sessions: rig.deps.sessions, logger: logging.New("test")}
	m.reMark = m.reMarkWithheldGap
	ctx := context.Background()
	const sessionID = "ses_remark_before_clear"
	if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	mark, err := m.noteRepositoryGap(ctx, sessionID)
	if err != nil {
		t.Fatalf("the loop's mark: %v", err)
	}
	m.reMarkWithheldGap(sessionID)
	m.repositoryGapSent(ctx, sessionID, mark)
	if owed, stored := m.owedRepositoryGap(sessionID), storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap; owed == "" && stored == "" {
		t.Errorf("a re-mark before the loop's clear lost the gap notice: owed=%q stored=%q", owed, stored)
	}
}

func openOwningStreamRegistry(t *testing.T, name string) (*bus.Client, *session.SessionRegistry) {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	reg, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open %s's registry: %v", name, err)
	}
	t.Cleanup(reg.StopWatch)
	return client, reg
}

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
		m.repositoryGapSent(ctx, sessionID, mark)
		if failWrite {
			bustest.Close(t, client)
		}
		m.reMarkWithheldGap(sessionID)
		return m.owedRepositoryGap(sessionID)
	}
	if owed := run("ses_remark_ok", false); owed == "" {
		t.Fatal("CONTROL: a working re-mark owed no mark; the row cannot tell")
	}
	if owed := run("ses_remark_fail", true); owed == "" {
		t.Error("a re-mark whose write failed owes no mark, though its next run should send a fresh one it noted")
	}
}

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
	if owed, stored, _ := run("ses_gap_sent_ok", false); owed == "" || stored == "" {
		t.Fatalf("CONTROL: a working re-mark before the loop's clear kept no mark (owed=%q stored=%q)", owed, stored)
	}
	owed, stored, mark := run("ses_gap_sent_fail", true)
	t.Logf("failed re-mark before the loop's clear: owed=%q stored=%q mark=%q", owed, stored, mark)
	if owed == "" || owed == mark || stored != "" {
		t.Errorf("a failed re-mark did not leave a fresh mark owed in memory alone: owed=%q mark=%q stored=%q (want owed non-empty and != mark, stored empty)", owed, mark, stored)
	}
}

// A session's progress and nak are passed on only until another pod may act on its consumer
// (sessionRelays.handOverLeft), and its done is acked whatever that bound says. The bound is the
// term's hand-over bound (relayTerm.handedOver, lease.UntilHandedOver), not its loss deadline: a
// graceful stop releases the lease before its relays' settle ends, and an answer inside the
// successor's wait still reaches the consumer that successor's restart reads. Past the bound a
// progress and a nak send the server nothing and the frame stays awaited, so the run's settle
// names it in doubt and its hand-over gives back no more: the pod that relays the session next
// sends it once more. A nak there could redeliver the message behind later ones on a consumer
// created again under the same name (processNak). A done is acked past the bound too, since the
// server acks by stream sequence and ignores an ack above the delivery pointer, so the ack can
// only drop a redelivery of a message the session took; it ends the frame. A received, which
// sends nothing, still marks the frame answered. A term a test made with no hand-over bound of its
// own is bound by its loss deadline.
func TestARelayPassesOnlyADonePastItsHandOverBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		term   *relayTerm
		inside bool
	}{
		{name: "inside the hand-over bound, past the loss deadline", inside: true, term: &relayTerm{ctx: context.Background(),
			untilLoss: func() time.Duration { return 0 }, handedOver: func() time.Duration { return time.Second }}},
		{name: "past the hand-over bound", term: &relayTerm{ctx: context.Background(),
			untilLoss: func() time.Duration { return 0 }, handedOver: func() time.Duration { return 0 }}},
		{name: "a term with no hand-over bound, inside its loss deadline", inside: true, term: &relayTerm{ctx: context.Background(),
			untilLoss: func() time.Duration { return time.Second }}},
		{name: "a term with no hand-over bound, past its loss deadline", term: &relayTerm{ctx: context.Background(),
			untilLoss: func() time.Duration { return 0 }}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.New("test"), term: row.term}
			run := &relayRun{sessionID: "ses_bound", outstanding: map[string]*relayFrame{}}
			for _, answer := range []struct {
				word                 string
				acks, progress, naks int32
			}{
				{word: bus.RelayReplyReceived},
				{word: bus.RelayReplyProgress, progress: 1},
				{word: bus.RelayReplyDone, acks: 1},
				{word: bus.RelayReplyNak, naks: 1},
			} {
				word := answer.word
				passes := answer.acks > 0 || row.inside
				if !passes {
					answer.progress, answer.naks = 0, 0
				}
				token := "TOKENOFTHEBOUNDFRAME" + strings.ToUpper(word)
				acker := &countingAcker{}
				frame := &relayFrame{run: run, acker: acker, delivered: 1}
				relays.frames[token] = frame
				run.outstanding[token] = frame
				relays.onReply(&natsgo.Msg{Subject: relays.replyPrefix + run.sessionID + "." + token, Data: []byte(word)})
				testwait.Returns(t, "the relay's answer to the session's "+word+" to end", relays.lines.Wait)
				if acks, progress, naks := acker.acks.Load(), acker.inProgress.Load(), acker.naks.Load(); acks != answer.acks || progress != answer.progress || naks != answer.naks {
					t.Fatalf("the session's %s sent the server %d acks, %d in progress and %d naks, want %d, %d and %d",
						word, acks, progress, naks, answer.acks, answer.progress, answer.naks)
				}
				if !frame.answered {
					t.Fatalf("the session's %s left the frame unmarked as answered", word)
				}
				ends := passes && (word == bus.RelayReplyDone || word == bus.RelayReplyNak)
				if awaited := relays.frames[token] != nil && run.outstanding[token] != nil; awaited == ends {
					t.Fatalf("after the session's %s the frame is still awaited: %t, want %t", word, awaited, !ends)
				}
			}
		})
	}
}
