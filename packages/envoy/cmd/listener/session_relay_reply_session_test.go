package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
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

func requireStillPending(t *testing.T, consumers *bus.SessionConsumers, sessionID string, seq uint64) {
	t.Helper()
	info, err := consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.NumAckPending != 1 || info.AckFloor.Stream >= seq {
		t.Fatalf("the consumer of %s has %d pending ack, ack floor %d; want the frame at seq %d still pending, acknowledged by nobody",
			sessionID, info.NumAckPending, info.AckFloor.Stream, seq)
	}
}

func TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt(t *testing.T) {
	t.Parallel()
	s1, s2 := newSessionUser(t, "ses_one_"), newSessionUser(t, "ses_two_")
	uri, listenerURI, listener := startSessionGrantHub(t, "relay-reply-sessions", s1, s2)
	consumers := observeConsumers(t, listenerURI)
	publisher := connectPublisher(t, listenerURI)
	one := startSessionStandInOn(t, s1.connect(t, uri), s1.id, answerDone)
	two := startSessionStandInOn(t, s2.connect(t, uri), s2.id, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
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
	token := heldFrame.msg.Reply[strings.LastIndex(heldFrame.msg.Reply, ".")+1:]
	forged := inbox + "." + s1.id + "." + token
	t.Logf("s1's own frame was answered on %s; s2's frame waits on %s; s1 forges %s", ownFrame.msg.Reply, heldFrame.msg.Reply, forged)

	one.reply(heldFrame, bus.RelayReplyDone)
	ctx := testwait.Context(t)
	testwait.Until(t, "the server to refuse s1's done on "+heldFrame.msg.Reply, func() ([]string, bool) {
		refusals := s1.refusals()
		if slices.Contains(refusals, heldFrame.msg.Reply) {
			return refusals, true
		}
		info, err := consumers.Info(ctx, s2.id)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", s2.id, err)
		}
		if info.NumAckPending == 0 || info.AckFloor.Stream >= heldFrame.seq {
			t.Fatalf("s1's done on s2's reply subject %s acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				heldFrame.msg.Reply, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		}
		return refusals, false
	})
	one.reply(relayedFrame{msg: &natsgo.Msg{Reply: forged}}, bus.RelayReplyDone)
	refusedLine := []string{`"msg":"` + relayRefusedReplyLine + `"`, `"session_id":"` + s2.id + `"`, `"reply_session_id":"` + s1.id + `"`}
	testwait.Until(t, "the listener to log that it refused s1's done on "+forged, func() (string, bool) {
		output := listener.Output.String()
		for line := range strings.SplitSeq(output, "\n") {
			if !slices.ContainsFunc(refusedLine, func(field string) bool { return !strings.Contains(line, field) }) {
				return line, true
			}
		}
		info, err := consumers.Info(ctx, s2.id)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", s2.id, err)
		}
		if info.NumAckPending == 0 || info.AckFloor.Stream >= heldFrame.seq {
			t.Fatalf("s1's done on %s, its own prefix carrying s2's frame token, acknowledged s2's frame (seq %d) away: the consumer of s2 has %d pending ack, ack floor %d",
				forged, heldFrame.seq, info.NumAckPending, info.AckFloor.Stream)
		}
		return output, false
	})
	requireStillPending(t, consumers, s2.id, heldFrame.seq)

	awaitSessionConsumerStored(t, publisher.Conn, s2.id)
	registerAsTheClientDoes(t, listener.port, consumerRegistration(s2.id, "epoch-2"))
	again := two.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{again}, held)
	two.reply(again, bus.RelayReplyDone)
	awaitAcked(t, consumers, s2.id, heldFrame.seq)

	if got := s1.refusals(); !slices.Equal(got, []string{heldFrame.msg.Reply}) {
		t.Fatalf("the server refused s1 publishes to %v, want only s2's reply subject %s", got, heldFrame.msg.Reply)
	}
	if got := s2.refusals(); len(got) != 0 {
		t.Fatalf("the server refused s2 publishes to %v, want none: its replies are under its own prefix", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionOnItsOwnGrantAnswersItsFramesAndTheConnectionProbe(t *testing.T) {
	t.Parallel()
	s1 := newSessionUser(t, "ses_own_grant_")
	uri, listenerURI, listener := startSessionGrantHub(t, "relay-own-grant", s1)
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
	if acker.acks.Load() != 1 || relays.frames[token] != nil || run.outstanding[token] != nil || !run.answered.Load() {
		t.Fatalf("the frame's own session's done: %d acks, frame still awaited %t, run answered %t; want one ack and the frame ended",
			acker.acks.Load(), relays.frames[token] != nil, run.answered.Load())
	}
}

func TestAReplyWithATokenPastItsSessionIDMovesNoFrameAndLogsNothing(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	relays := &sessionRelays{replyPrefix: "relay.reply.", frames: map[string]*relayFrame{}, logger: logging.NewWithWriter("test", &logs)}
	run := &relayRun{sessionID: "ses_two", outstanding: map[string]*relayFrame{}}
	acker := &countingAcker{}
	const token = "TOKENOFTHEFRAMEOFSESTWO234"
	frame := &relayFrame{run: run, acker: acker, sentAt: time.Now(), delivered: 1}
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

func TestTheRelayHoldsAnUnboundOrExpiredSessionFrame(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newEdgeRigServing(t, []string{"PRIV"}, func(m *sessionRelays) { m.clock = fake })
	const sessionID = "ses_relay_loop_hold"
	agent := contracts.LegacyAgentSubject(sessionID)
	msg := bus.SessionMessage{Subject: agent, Data: []byte(`{"topic":"notifications.agent.ses_relay_loop_hold"}`)}
	if _, verdict := rig.relays.edgeWithholds(sessionID, msg); verdict.action != frameHold {
		t.Fatalf("unbound session: got %+v, want hold", verdict)
	}
	token := rig.personToken(sessionID, "PRIV")
	standIn := rig.standIn(t, sessionID)
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "register the edge session")
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)

	entry, found, err := rig.relays.sessions.StoredByWriter(t.Context(), sessionID)
	if err != nil || !found || entry.Edge == nil {
		t.Fatalf("read the registered binding: found=%t, err=%v", found, err)
	}
	fake.Set(agenttoken.AnswerEnds(time.UnixMilli(entry.Edge.CheckedAt())))
	_, seq := rig.storeEvent(t, agent)
	fake.AwaitArmedAt(t, "the relay to back off without acknowledging the expired frame", fake.Now().Add(relayRetryFirst))
	standIn.silent.Store(true)
	marker := listenerTestEnvelope(agent, "after-expired-"+id.New())
	if err := rig.relays.delivery.consumers.Publish(t.Context(), &natsgo.Msg{
		Subject: socketTestSubject(sessionID),
		Header:  natsgo.Header{bus.RelayHeaderStreamSeq: {"0"}},
		Data:    marshalListenerEnvelope(t, marker),
	}); err != nil {
		t.Fatal(err)
	}
	requireFrames(t, standIn.receive(t, 1), marker)
	requireStillPending(t, rig.consumers, sessionID, seq)
}

func TestAnEdgeRelayNeedsACurrentStoredBinding(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	registry := rig.harness.sessions
	const id = "ses_bound_relay"
	entry := session.SessionEntry{MachineID: "edge-a", Delivery: session.DeliveryConsumer, Projects: []string{"PRIV"}}
	entry.Edge = session.NewEdgeBinding("token-a", "person", time.Now().UnixMilli())
	ctx := t.Context()
	if _, revision, err := registry.ReserveRegistration(ctx, id, entry, func() error { return nil }, nil); err != nil || revision == 0 {
		t.Fatalf("bind the registration: revision=%d err=%v", revision, err)
	}
	if _, _, err := registry.PutWithin(ctx, id, entry, nil); err != nil {
		t.Fatal(err)
	}
	grant, err := newEdgeGrant("edge-a", metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{sessions: registry, cfg: listenerDeliveryHandlerConfig{edge: grant}}
	frame := bus.SessionMessage{Subject: "notifications.dispatch.issue.PRIV.PRIV-1", Data: []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1"}`)}
	if _, got := relays.edgeWithholds(id, frame); got.action != framePass {
		t.Fatalf("control: the stored binding must pass a project frame, got %+v", got)
	}
	if outcome, err := registry.DeleteIf(ctx, id, session.DeleteConditions{EdgeToken: entry.Edge.Token()}); err != nil || outcome != session.EntryDeleted {
		t.Fatalf("delete bound session: outcome=%v, err=%v", outcome, err)
	}
	if _, got := relays.edgeWithholds(id, frame); got.action != frameHold {
		t.Fatalf("after removal the old binding cannot pass a frame, got %+v (answer life %s)", got, agenttoken.AnswerLife)
	}
}
