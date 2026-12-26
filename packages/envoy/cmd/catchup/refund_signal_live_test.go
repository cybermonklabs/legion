//go:build natslive

package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type drainRefund struct {
	ctx     string
	budget  string
	charged uint64
	charge  int64
	read    *testnats.Withheld
}

// heldChange is a change chargedChange sent: its id, the refund its charge is owed once it ends
// with its text unstored, the channel its answer comes on, and when its text's store reached the
// row's proxy.
type heldChange struct {
	id     string
	refund drainRefund
	answer <-chan changeAnswer
	stored time.Time
}

// changeAnswer is the answer a change's request came back with, or why none came, and when.
type changeAnswer struct {
	data []byte
	err  error
	at   time.Time
}

// chargedChange registers drainSession's refund context at a full byte budget and sends, as that
// context, an unfollow part of one topic text whose store the row's proxy holds back, so the store
// goes unanswered. It returns once the change has charged the text to the budget.
func (row *drainRow) chargedChange() heldChange {
	t := row.t
	t.Helper()
	authority := native.NewContextAuthority("person", false, []string{catchuptest.CopyProject, "REFUND"}, "", 0)
	cid, err := native.ContextID(drainSession, authority)
	if err != nil {
		t.Fatal(err)
	}
	row.writer.Register(catchuptest.Registration{
		SessionID: drainSession, ContextID: cid, Authority: authority,
		Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: row.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: row.writer.MailboxTail(), At: time.Now()}},
	})
	client := row.rig.cluster.Connect(t, 1, row.rig.cluster.Session(t, drainSession, cid))
	change := id.New()
	topic := "notifications.test.refund." + strings.Repeat("x", 3000)
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatal(err)
	}
	textSubject, err := native.ContextTopicKeySubject(drainSession, cid, digest)
	if err != nil {
		t.Fatal(err)
	}
	store := row.proxy.Withhold(textSubject, "")
	budget, err := native.ContextBudgetKeySubject(drainSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	budgetKey, err := native.ContextBudgetKey(drainSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	previous, readErr := (&bus.Client{Conn: row.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, budget)
	if readErr != nil && !errors.Is(readErr, bus.ErrNoMessage) {
		t.Fatal(readErr)
	}
	row.writer.WriteKey(budgetKey, []byte(encoded(listenerwire.CatchupContextByteBudget{Balance: 20157440, AtMs: uint64(time.Now().UnixMilli()), Nonce: "1111111111111111"})), previous.Sequence)
	t.Cleanup(store.Drop)
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		t.Fatal(err)
	}
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbUnfollow), drainSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	answers := make(chan changeAnswer, 1)
	held := make(chan time.Time, 1)
	go func() {
		select {
		case <-store.Held():
			held <- time.Now()
		case <-t.Context().Done():
		}
	}()
	go func() {
		msg, err := client.RequestWithContext(testnats.Context(t), subject, body)
		if err != nil {
			answers <- changeAnswer{err: err, at: time.Now()}
			return
		}
		answers <- changeAnswer{data: msg.Data, at: time.Now()}
	}()
	// The answer is read only while the store is not held, so a row still takes the answer of a
	// change whose store the proxy holds.
	var stored time.Time
	early := testwait.Until(t, "the charged part's withheld store, or the change's answer before it", func() (*changeAnswer, bool) {
		select {
		case stored = <-held:
			return nil, true
		default:
		}
		select {
		case got := <-answers:
			return &got, true
		default:
			return nil, false
		}
	})
	if early != nil {
		t.Fatalf("the change %s was answered %q (%v) before its text's store reached the row's proxy", change, early.data, early.err)
	}
	charged, err := (&bus.Client{Conn: row.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, budget)
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](charged.Data)
	charge := int64(len(text) + 2560)
	if err != nil || value.Balance != 20157440-charge {
		t.Fatalf("part's charged budget = %s, %v", charged.Data, err)
	}
	return heldChange{id: change, refund: drainRefund{ctx: cid, budget: budget, charged: charged.Sequence, charge: charge}, answer: answers, stored: stored}
}

// pendingRefund is the refund of a charged change (chargedChange) that a write of its head ends
// with its text unstored, once the row's proxy holds the refund's first read of the budget.
func (row *drainRow) pendingRefund() drainRefund {
	t := row.t
	t.Helper()
	refund := row.chargedChange().refund
	refund.read = row.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, refund.budget)
	t.Cleanup(refund.read.Drop)
	head := row.writer.Head(drainSession, refund.ctx)
	row.writer.Landed(drainSession, refund.ctx, row.writer.WriteHead(drainSession, refund.ctx, *head.Value, head.Revision))
	testwait.Receive(t, "the pending refund's first held read", refund.read.Held())
	return refund
}

// refundedBudget is refund's budget as the leader holds it now, and whether it holds the charge
// again: a write after the charge at the full budget.
func (row *drainRow) refundedBudget(refund drainRefund) (bus.SubjectMessage, bool) {
	row.t.Helper()
	msg, err := (&bus.Client{Conn: row.operator}).LastBySubject(testnats.Context(row.t), catchuptest.ContextRecordsStream, refund.budget)
	if err != nil {
		row.t.Fatal(err)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](msg.Data)
	return msg, err == nil && value.Balance == 20157440 && msg.Sequence > refund.charged
}

func (row *drainRow) requireRefunded(refund drainRefund) {
	row.t.Helper()
	if msg, refunded := row.refundedBudget(refund); !refunded {
		row.t.Errorf("budget after process exit = %s at %d; want its refund after charge %d", msg.Data, msg.Sequence, refund.charged)
	}
}

func requireDroppedRefund(t *testing.T, logged string, refund drainRefund) {
	t.Helper()
	var lost []map[string]any
	for _, line := range logtest.JSONLines(t, logged) {
		if line["msg"] == "budget refund lost" {
			lost = append(lost, line)
		}
	}
	if len(lost) != 1 {
		t.Fatalf("process logged %d lost refunds, want one: %s", len(lost), logged)
	}
	line := lost[0]
	if line["kind"] != "refund_dropped" || line["sid"] != drainSession || line["ctx"] != refund.ctx || line["charge"] != float64(refund.charge) || line["nonce"] != "" {
		raw, _ := json.Marshal(line)
		t.Errorf("dropped refund line = %s", raw)
	}
	if strings.Contains(logged, `"kind":"refund_unknown"`) {
		t.Error("held read was counted as an unknown sent refund")
	}
}
