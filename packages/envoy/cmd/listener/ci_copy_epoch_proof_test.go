package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// ciCopyEpochAnswer is the final answer that the copy stream's leader gives the session relay after the exact GET
// of a reference's copy answered not-found, while the stream still holds the copy at the reference's epoch.
type ciCopyEpochAnswer struct {
	name string
	// shift moves the creation time that the leader answers: back for an older epoch than the reference's, on for a
	// newer one.
	shift time.Duration
	// state changes the leader's final state; nil keeps the server's, which holds the copy in range and unlisted.
	state func(map[string]any)
	// settles is set where the answer proves that the newer stream cannot hold the copy.
	settles bool
}

func emptyCopyState(state map[string]any) {
	state["messages"], state["first_seq"], state["last_seq"] = 0, 0, 0
	delete(state, "num_deleted")
	delete(state, "deleted")
	delete(state, "lost")
}

// TestTheRelaySettlesACICopyOnAnotherEpochOnlyWhereTheNewerStreamCannotHoldIt: an epoch is only the copy
// stream's creation time, so only a leader's answer at a newer epoch whose whole final state places the reference's
// sequence below its first, among its listed deletions or above its last acknowledges the reference as ci_copy_absent.
// Every other answer at another epoch keeps the reference for the NAK retry, which delivers the copy once its exact GET
// answers.
func TestTheRelaySettlesACICopyOnAnotherEpochOnlyWhereTheNewerStreamCannotHoldIt(t *testing.T) {
	t.Parallel()
	for _, row := range []ciCopyEpochAnswer{
		{name: "a leader answering an older epoch whose stream never held the copy", shift: -time.Hour, state: emptyCopyState},
		{name: "a newer epoch whose deleted list leaves out a deletion its count names", shift: time.Hour, state: func(state map[string]any) {
			emptyCopyState(state)
			state["num_deleted"] = 1
		}},
		{name: "a newer epoch holding the copy in range and unlisted", shift: time.Hour},
		{name: "an empty stream at a newer epoch", shift: time.Hour, state: emptyCopyState, settles: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testCICopyEpochAnswer(t, row)
		})
	}
}

func testCICopyEpochAnswer(t *testing.T, row ciCopyEpochAnswer) {
	t.Helper()
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	var unreadable atomic.Bool
	reads := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.MSG.GET."+cievidence.CopiesStream, func(data []byte) ([]byte, error) {
		if unreadable.Load() {
			return []byte(`{"seq":18446744073709551615}`), nil
		}
		return data, nil
	})
	var answered atomic.Int64
	info := startCopyStreamInfoAnswers(t, reads.URL(), uri, func(data []byte) ([]byte, error) {
		if !unreadable.Load() {
			return data, nil
		}
		answered.Add(1)
		return row.answer(data)
	})
	rig := newRelayRigUnownedOn(t, relayRigClient(t, info.URL()), info.URL(), relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	shortenEdgeNakLadder(rig.relays)
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
		t.Fatalf("UNKNOWN: make the copy stream: %v", err)
	}
	const follower = "ses_ci_epoch_proof"
	const kind = "notifications.github.acme.widgets.ci.>"
	registerFollowedSession(t, rig.sessionConsumerRig, follower, "first", contracts.LegacyAgentSubject(follower), kind)
	awaitSessionConsumerStored(t, direct, follower)
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "epoch-proof", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatalf("UNKNOWN: decode the fixture: %v", err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("UNKNOWN: the fixture has no raw copy")
	}
	delivery := raw
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	store := func(item contracts.Envelope) uint64 {
		t.Helper()
		ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("UNKNOWN: store %s: %v", item.Topic, err)
		}
		return ack.Sequence
	}
	rawSeq := store(raw)
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, rawSeq, testCopyEpoch(t, js))
	if err != nil {
		t.Fatalf("UNKNOWN: make the receipt: %v", err)
	}
	receiptSeq := store(receipt)
	refSeq := store(ciReference(t, delivery, receipt, receiptSeq))
	_, fenceSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(follower))
	unreadable.Store(true)
	client := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.subscribe(t, consumerRegistration(follower, "resume", contracts.LegacyAgentSubject(follower), kind))
	rig.relays.setOwned(endlessTerm())
	frames := client.receive(t, 2)
	if frames[0].seq != receiptSeq || frames[0].item.EventID != receipt.EventID || frames[1].seq != fenceSeq {
		t.Fatalf("UNKNOWN: the reference reached the session before the message behind it, so its exact GET did not answer not-found: %+v", frames)
	}
	const withheld = "listener withheld a frame from a session"
	absent := map[string]any{"session_id": follower, "subject": delivery.Topic, "reason": "ci_copy_absent"}
	if row.settles {
		requireSettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
		if logs := rig.harness.logs.String(); len(linesIn(logs, withheld, absent)) == 0 {
			t.Errorf("the settled reference was not withheld as ci_copy_absent:\n%s", logs)
		}
		rig.noneThroughMarker(t, client, follower)
		return
	}
	testwait.Until(t, "the relay to settle the reference or ask the copy stream's leader a second time", func() (string, bool) {
		logs := rig.harness.logs.String()
		return logs, answered.Load() >= 2 || len(linesIn(logs, withheld, absent)) > 0
	})
	if logs := rig.harness.logs.String(); len(linesIn(logs, withheld, absent)) != 0 {
		t.Fatalf("the relay acknowledged the reference as ci_copy_absent, though the copy stream still holds the copy at the reference's epoch and this answer cannot prove it gone:\n%s", logs)
	}
	requireUnsettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
	if logs := rig.harness.logs.String(); len(linesIn(logs, "listener could not resolve a CI copy reference; the consumer will retry it",
		map[string]any{"session_id": follower, "stream_seq": float64(refSeq)})) == 0 {
		t.Errorf("the retried reference was not logged as unresolved:\n%s", logs)
	}
	unreadable.Store(false)
	retried := client.receive(t, 1)[0]
	if retried.seq != refSeq || retried.item.Payload != body || retried.item.Topic != delivery.Topic {
		t.Fatalf("the copy was not delivered once its exact GET answered: %+v", retried)
	}
	awaitAcked(t, rig.consumers, follower, fenceSeq)
	rig.noneThroughMarker(t, client, follower)
}

// answer passes the server's own STREAM.INFO answer of the copy stream through the row.
func (row ciCopyEpochAnswer) answer(data []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var answer map[string]any
	if err := decoder.Decode(&answer); err != nil {
		return nil, err
	}
	created, _ := answer["created"].(string)
	state, _ := answer["state"].(map[string]any)
	at, err := time.Parse(time.RFC3339Nano, created)
	if err != nil || state == nil {
		return nil, fmt.Errorf("the copy stream's info answer lacks a creation time or a state (%v): %s", err, data)
	}
	answer["created"] = at.Add(row.shift).Format(time.RFC3339Nano)
	if row.state != nil {
		row.state(state)
	}
	return json.Marshal(answer)
}

// startCopyStreamInfoAnswers relays to target and answers each STREAM.INFO request of the copy stream with the
// answer of the server at origin, passed through answer.
func startCopyStreamInfoAnswers(t *testing.T, target, origin string, answer func([]byte) ([]byte, error)) *testnats.UnansweredRelay {
	t.Helper()
	conn := testnats.Connect(t, origin)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	subject := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
	inbox := conn.NewInbox()
	sub, err := conn.Subscribe(inbox, func(msg *natsgo.Msg) {
		reply, err := conn.RequestWithContext(ctx, subject, msg.Data)
		if err != nil {
			t.Errorf("UNKNOWN: read the copy stream's info: %v", err)
			return
		}
		data, err := answer(reply.Data)
		if err != nil {
			t.Errorf("UNKNOWN: rewrite the copy stream's info answer: %v", err)
			data = reply.Data
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("UNKNOWN: answer the copy stream's info request: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("UNKNOWN: subscribe the copy stream's info answerer: %v", err)
	}
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	t.Cleanup(func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe the copy stream's info answerer: %v", err)
		}
		testwait.ReceiveInCleanup(t, "the copy stream's info answerer to finish", closed)
	})
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("UNKNOWN: flush the copy stream's info answerer: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, target, subject)
	relay.Misdirect(0, math.MaxInt, inbox)
	return relay
}
