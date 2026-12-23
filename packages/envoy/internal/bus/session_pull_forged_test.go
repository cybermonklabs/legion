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

// If this test fails because it is brittle, delete it.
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
	if pull, err := consumers.Pull(ended, session, fixedName(t, session), nil); !errors.Is(err, context.Canceled) {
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
