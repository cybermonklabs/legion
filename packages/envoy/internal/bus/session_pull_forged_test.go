package bus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pullDroppedLine = "session consumer pull dropped a message its consumer did not deliver: its reply is not the consumer's acknowledgement subject"

type forger struct{ conn *nats.Conn }

func newForger(t *testing.T) *forger {
	t.Helper()
	conn, err := nats.Connect(testnats.URL(t))
	if err != nil {
		t.Fatalf("connect the forger: %v", err)
	}
	t.Cleanup(conn.Close)
	return &forger{conn: conn}
}

func (f *forger) publish(t *testing.T, ctx context.Context, inbox, reply, data string) {
	t.Helper()
	if err := f.conn.PublishMsg(&nats.Msg{Subject: inbox, Reply: reply, Data: []byte(data)}); err != nil {
		t.Fatalf("publish into %s: %v", inbox, err)
	}
	if err := f.conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the forger: %v", err)
	}
}

const rowWaitMargin = 30 * time.Second

func rowWait(t *testing.T) context.Context {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		t.Cleanup(cancel)
		return ctx
	}
	if time.Until(deadline) <= rowWaitMargin {
		t.Fatalf("the test binary's deadline leaves %s, not more than rowWaitMargin (%s): raise -timeout",
			time.Until(deadline).Round(time.Millisecond), rowWaitMargin)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-rowWaitMargin))
	t.Cleanup(cancel)
	return ctx
}

func requireSubscribed(t *testing.T, ctx context.Context, pull *SessionPull) {
	t.Helper()
	if err := pull.watch.conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the pull's connection, so the server holds its inbox subscription: %v", err)
	}
}

func nextWithin(t *testing.T, ctx context.Context, pull *SessionPull) SessionMessage {
	t.Helper()
	msg, err := pull.Next(ctx)
	if err != nil {
		t.Fatalf("next message: %v", err)
	}
	return msg
}

// A message another client publishes into a pull's inbox is not one its consumer delivered: its
// reply is not the consumer's acknowledgement subject ($JS.ACK.<stream>.<consumer>.…), and the
// pull drops it there, so Next hands its caller the consumer's own message after it, and writes
// one WARN line for it, then at most one a minute, each counting the drops held back before it.
//
// Before the pull checked the reply, Next handed the forged message to sessionMessageOf, whose
// read of the delivery from the reply (nats.Msg.Metadata) failed, and Next returned that error:
// a relay restarts its run at the ack floor on it, so any connection that can publish into the
// inbox could restart a session's relay as often as it liked.
//
// The minute runs on the pull's own clock (SessionConsumers.pullClock), a fake only the row
// moves: drop reads it, so which drop falls inside the minute is the row's to set, not the
// machine's pace. The row ends on a marker the pull hands over next (requireMarkerNext): no
// forged message was handed over after all.
func TestAPullDropsAMessageItsConsumerDidNotDeliver(t *testing.T) {
	t.Parallel()
	owner, consumers, logs := sessionConsumersLogging(t)
	pullClock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	consumers.pullClock = pullClock
	ctx := testwait.Context(t)
	const session = "ses_inboxed"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	wait := rowWait(t)
	pull := pullSession(t, consumers, session)
	requireSubscribed(t, wait, pull)
	forger := newForger(t)
	forgeThenStore := func(reply, body string, moved bool) {
		t.Helper()
		forger.publish(t, wait, pull.inbox, reply, "forged")
		stored := publishStored(t, owner, agent, body)
		if moved {
			waitForQueued(t, pull, 1)
		}
		msg := nextWithin(t, wait, pull)
		if msg.StreamSeq != stored || string(msg.Data) != body {
			t.Fatalf("the pull handed over message %d %q, want the stored message %d %q", msg.StreamSeq, msg.Data, stored, body)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack message %d: %v", stored, err)
		}
	}
	droppedHeld := func() int {
		pull.mu.Lock()
		defer pull.mu.Unlock()
		return pull.droppedHeld
	}

	forgeThenStore("_INBOX.forged", "stored", false)
	requireOneLine(t, logs, "WARN", pullDroppedLine, session, map[string]any{
		"consumer": "s-" + session, "reply": "_INBOX.forged", "held": uint64(0),
	})

	forgeThenStore("_INBOX.forged.again", "stored again", false)
	if held := droppedHeld(); held != 1 {
		t.Fatalf("after a second drop within the minute the pull holds %d back from its line, want 1", held)
	}
	if lines := sessionLines(t, logs, pullDroppedLine, session); len(lines) != 1 {
		t.Fatalf("the pull logged %d drops for 2 within a minute, want the first alone: %v", len(lines), lines)
	}
	pullClock.Advance(sessionPullDroppedLogEvery)
	forgeThenStore("_INBOX.forged.third", "stored third", true)
	lines := sessionLines(t, logs, pullDroppedLine, session)
	if len(lines) != 2 || lines[1]["reply"] != "_INBOX.forged.third" || lines[1]["held"] != json.Number("1") {
		t.Fatalf("once a minute had passed the pull logged %v, want a second line for _INBOX.forged.third holding 1", lines)
	}
	requireMarkerNext(t, owner, pull, agent)
}

// A message in session one's pull inbox whose reply is session two's acknowledgement subject for
// a message session two holds unanswered is not delivered, and so acknowledges nothing: the
// relay of session one never sends it as a frame, and session one's done on that frame cannot
// acknowledge session two's message away.
//
// Over the wire the server refuses it before it reaches the inbox: nats-server refuses a client's
// publish whose reply subject begins $JS.ACK. (server/client.go processInboundClientMsg,
// isReservedReply, in each release read from v2.10.22 to v2.15.3, which spans every one the
// listener runs on), which the first half requires. The second half hands the same message to the
// pull's subscription callback, receive, as a server route that did not refuse it would, and is
// the half the pull's own check stands for: without it, Next returned the message and its Ack
// acknowledged session two's.
//
// Neither absence is held as a quiet span. That session one's pull handed nothing over is shown by
// a marker stored on session one's agent subject, which the pull must hand over next. Over the
// wire, the forger's publish was flushed, so the server had read it, before the marker is
// published, and the server writes to the pull's connection in the order it routes; handed to
// receive, the message is queued, if at all, before the marker is even published. Either way a
// forged message handed over comes ahead of the marker, and the row then fails naming it,
// acknowledges it as session one's relay would, and requires the marker after it.
//
// That nothing acknowledged session two's message is shown by a marker of session two's own,
// which its pull takes and acknowledges with AckSync, and one read of session two's consumer once
// that answer is in. Both pulls run on the consumers' one connection (SessionConsumers.Pull takes
// s.client.Connection()), so their acks reach the server in the order they were sent, and
// nats-server takes a consumer's acks one after another in the order they arrive (v2.15.1
// server/consumer.go: pushAck queues each, 2833-2836; processInboundAcks takes them in that
// order, 5326-5330; processAckMsgLocked drops an acked message from pending and moves the ack
// floor, 3790-3800, before updateAcks or processAck answers an AckSync, 3141-3146 and 2878-2881).
// So an ack of session two's message that session one's pull sent before the marker's ack was
// taken before AckSync returned. The marker itself is acked, so session two still holds exactly
// its unanswered message. Both consumers carry an ack wait past the test binary's deadline
// (pastTheDeadline), so neither delivers a message again on it ahead of a marker however
// long the machine takes.
func TestAMessageInAPullsInboxNamingAnotherConsumersAckIsNotDeliveredAndAcksNothing(t *testing.T) {
	t.Parallel()
	owner, consumers, logs := sessionConsumersLogging(t)
	ctx := testwait.Context(t)
	const one, two = "ses_forging", "ses_forged"
	agentOne, agentTwo := contracts.LegacyAgentSubject(one), contracts.LegacyAgentSubject(two)
	for _, session := range []string{one, two} {
		if _, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
			t.Fatalf("ensure %s: %v", session, err)
		}
	}
	seq := publishStored(t, owner, agentTwo, "two's")
	twoPull := pullSession(t, consumers, two)
	held := next(t, twoPull)
	if held.StreamSeq != seq {
		t.Fatalf("session two's pull handed over %d, want %d", held.StreamSeq, seq)
	}
	ack := held.SessionAcker.(sessionAck).msg.Reply
	waitForAckPending(t, consumers, two, 1)
	requireHeld := func(when string) {
		t.Helper()
		marker := requireMarkerNext(t, owner, twoPull, agentTwo)
		if err := marker.SessionAcker.(sessionAck).msg.AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatalf("%s: ack session two's marker at %d: %v", when, marker.StreamSeq, err)
		}
		info := consumerInfo(t, consumers, two)
		if info.NumAckPending != 1 || info.AckFloor.Stream >= seq {
			t.Fatalf("%s: session two's consumer holds %d awaiting an ack with its ack floor %d, want message %d still awaiting one: it was acknowledged away", when, info.NumAckPending, info.AckFloor.Stream, seq)
		}
	}
	pull := pullSession(t, consumers, one)
	wait := rowWait(t)
	requireSubscribed(t, wait, pull)
	requireMarkerFirst := func(when string) {
		t.Helper()
		marker := publishStored(t, owner, agentOne, "one's marker")
		got := next(t, pull)
		if got.StreamSeq != marker {
			t.Errorf("%s, session one's pull handed over a message on %s (%q) with reply %s ahead of its marker at %d, and its ack went to that reply",
				when, got.Subject, got.Data, got.SessionAcker.(sessionAck).msg.Reply, marker)
			if err := got.Ack(); err != nil {
				t.Fatalf("ack the message the pull handed over: %v", err)
			}
			got = next(t, pull)
		}
		if got.StreamSeq != marker || got.Delivered != 1 {
			t.Fatalf("%s, session one's pull handed over %d (delivery %d), want its marker at %d on its first delivery", when, got.StreamSeq, got.Delivered, marker)
		}
	}

	forger := newForger(t)
	forger.publish(t, wait, pull.inbox, ack, "forged")
	refused := forger.conn.LastError()
	if !errors.Is(refused, nats.ErrPermissionViolation) || !strings.Contains(refused.Error(), "Permissions Violation for Publish with Reply of") {
		t.Fatalf("the server answered the forger's publish with reply %s with %v, want its refusal for the reply subject", ack, refused)
	}
	t.Logf("the server refused the forger's publish: %q", refused)
	requireMarkerFirst("over the wire")
	requireHeld("over the wire")

	pull.receive(&nats.Msg{Subject: pull.inbox, Reply: ack, Data: []byte("forged"), Sub: pull.sub})
	requireMarkerFirst("handed to the pull's inbox")
	requireHeld("handed to the pull's inbox")
	requireOneLine(t, logs, "WARN", pullDroppedLine, one, map[string]any{"consumer": "s-" + one, "reply": ack})
}

// HeardServer tells a pull that has heard the server from one that has not by whether receive took
// anything of the server's, not by the moment it took it at: a clock may read any moment, the zero
// time among them, and a heartbeat taken at that moment is heard all the same. Each row starts a
// pull on a fake at its origin, asks before the server sent anything, hands receive a heartbeat as
// nats.go decodes the server's (a status with no reply, Status 100), asks again at once, and asks
// once more after the fake has moved, for the span on the pull's clock since that heartbeat.
func TestAPullThatHeardAHeartbeatAtTheZeroTimeHasHeardTheServer(t *testing.T) {
	t.Parallel()
	const moved = 7 * time.Second
	for _, row := range []struct {
		name   string
		origin time.Time
	}{
		{"at the zero time", time.Time{}},
		{"at a moment past it", time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pullClock := clocktest.New(row.origin)
			pull := &SessionPull{inbox: "_INBOX.heard", clock: pullClock, wake: make(chan struct{}, 1)}
			if ago, heard := pull.HeardServer(); heard {
				t.Fatalf("before the server sent anything, HeardServer answered %s ago, want not heard", ago)
			}
			pull.receive(&nats.Msg{Subject: pull.inbox, Header: nats.Header{"Status": {pullStatusHeartbeat}, "Description": {"Idle Heartbeat"}}})
			if ago, heard := pull.HeardServer(); !heard || ago != 0 {
				t.Fatalf("at once after a heartbeat at %s, HeardServer answered %s, heard %t; want 0s, heard", row.origin, ago, heard)
			}
			pullClock.Advance(moved)
			if ago, heard := pull.HeardServer(); !heard || ago != moved {
				t.Fatalf("%s after a heartbeat at %s, HeardServer answered %s, heard %t; want %s, heard", moved, row.origin, ago, heard, moved)
			}
		})
	}
}

// A pull whose caller's context has already ended sends no pull request: Pull answers that
// context's error, and the consumer still holds its message for the next pull, as its first
// delivery. Before, Pull sent its request whatever its context said (connForRequest reads only
// whether the connection is up), so a relay whose run lost its session during its restart
// (cmd/listener's sessionRelays.restart) still pulled every message the consumer held, into a pull
// its hand-over then gave back, each as a further delivery.
func TestAPullWhoseContextEndedSendsNoPullRequest(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	const session = "ses_pull_context_ended"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	stored := publishStored(t, owner, agent, "held")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if pull, err := consumers.Pull(ended, session, fixedName(t, session)); !errors.Is(err, context.Canceled) {
		if pull != nil {
			pull.Stop()
		}
		t.Fatalf("a pull started on an ended context answered %v, want context.Canceled and no pull request sent", err)
	}
	msg := nextWithin(t, rowWait(t), pullSession(t, consumers, session))
	if msg.StreamSeq != stored || msg.Delivered != 1 {
		t.Fatalf("the next pull was handed message %d as delivery %d, want message %d as its first delivery: a request of the ended pull took it", msg.StreamSeq, msg.Delivered, stored)
	}
}
