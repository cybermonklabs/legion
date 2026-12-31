package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

const copyEpochJob = `{"action":"completed","repository":{"full_name":"acme/widgets"},` +
	`"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`

// copyEpochRig is a webhook route with CI copies on and its copy-stream identity bound to the
// listener's connection as main binds them, beside an operator connection that replaces
// ENVOY_CI_COPIES.
type copyEpochRig struct {
	js       nats.JetStreamContext
	listener *nats.Conn
	identity *ciCopyEpoch
	handler  http.Handler
}

func newCopyEpochRig(t *testing.T) *copyEpochRig {
	t.Helper()
	_, url := testnats.Start(t)
	return newCopyEpochRigOver(t, url, url)
}

func newCopyEpochRigOver(t *testing.T, url, listenerURL string, options ...bus.ConnectOption) *copyEpochRig {
	t.Helper()
	operator := testnats.Connect(t, url)
	t.Cleanup(operator.Close)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	rig := &copyEpochRig{js: js, identity: &ciCopyEpoch{logger: logging.New("test")}}
	rig.createCopies(t)
	if _, err := js.AddStream(&nats.StreamConfig{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}}); err != nil {
		t.Fatal(err)
	}
	client := connectWebhookBus(t, listenerURL, options...)
	rig.listener = client.Conn
	if err := rig.identity.bind(testnats.Context(t), client.Conn); err != nil {
		t.Fatal(err)
	}
	rig.handler = webhook.GitHubHandler(webhookSecret, "@legion", "", client, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithCICopies(true, rig.identity.Load, rig.identity.Read))
	return rig
}

// createCopies and liveEpoch give a stream's epoch as its broker creation time in Unix
// microseconds, computed here rather than with the bus.StreamEpoch that the code under test calls.
func (r *copyEpochRig) createCopies(t *testing.T) int64 {
	t.Helper()
	info, err := r.js.AddStream(&nats.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}})
	if err != nil {
		t.Fatal(err)
	}
	return info.Created.UnixMicro()
}

func (r *copyEpochRig) liveEpoch(t *testing.T) int64 {
	t.Helper()
	info, err := r.js.StreamInfo("ENVOY_CI_COPIES", testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return info.Created.UnixMicro()
}

// replaceCopies deletes ENVOY_CI_COPIES and creates it again, and returns the new epoch.
func (r *copyEpochRig) replaceCopies(t *testing.T) int64 {
	t.Helper()
	old := r.liveEpoch(t)
	if err := r.js.DeleteStream("ENVOY_CI_COPIES"); err != nil {
		t.Fatal(err)
	}
	replaced := r.createCopies(t)
	if replaced == old {
		t.Fatalf("the recreated stream kept the epoch %d", old)
	}
	return replaced
}

// deliver sends one signed workflow_job delivery and returns the answer's status code. The route
// must answer while another holder has the identity's lock.
func (r *copyEpochRig) deliver(t *testing.T, delivery string) int {
	t.Helper()
	answered := startWebhookDelivery(r.handler, githubDelivery("workflow_job", delivery, copyEpochJob))
	return testwait.Receive(t, "the webhook to answer delivery "+delivery, answered).Code
}

func (r *copyEpochRig) stored(t *testing.T, stream string) []*nats.RawStreamMsg {
	t.Helper()
	info, err := r.js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	var messages []*nats.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, msg)
	}
	return messages
}

func (r *copyEpochRig) receipts(t *testing.T) []contracts.GitHubCIReceipt {
	t.Helper()
	return decodeCICopyReceipts(t, r.stored(t, cievidence.ReceiptsStream))
}

func decodeCICopyReceipts(t *testing.T, messages []*nats.RawStreamMsg) []contracts.GitHubCIReceipt {
	t.Helper()
	var receipts []contracts.GitHubCIReceipt
	for _, msg := range messages {
		receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelopeIn(t, msg))
		if err != nil {
			t.Fatalf("decode CI receipt at stream sequence %d: %v", msg.Sequence, err)
		}
		receipts = append(receipts, receipt)
	}
	return receipts
}

func envelopeIn(t *testing.T, msg *nats.RawStreamMsg) contracts.Envelope {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func requireCICopyReceiptPair(t *testing.T, receipts []contracts.GitHubCIReceipt, delivery string, epoch int64, copySequence uint64) {
	t.Helper()
	if len(receipts) != 2 {
		t.Fatalf("delivery %s has %d Dispatch receipts, want one intent and one accepted receipt: %+v", delivery, len(receipts), receipts)
	}
	for _, receipt := range receipts {
		if receipt.DeliveryGUID != delivery || !receipt.ReceiptFirst || receipt.RawStream != cievidence.CopiesStream || receipt.RawEpoch != epoch {
			t.Fatalf("receipt %+v, want a receipt of delivery %s in %s epoch %d", receipt, delivery, cievidence.CopiesStream, epoch)
		}
	}
	intent, accepted := receipts[0], receipts[1]
	if intent.CopyAccepted || intent.RawSequence > copySequence || !accepted.CopyAccepted || accepted.RawSequence != copySequence {
		t.Fatalf("delivery %s receipts in order = %+v; want intent at or before copy %d, then acceptance of exactly copy %d",
			delivery, receipts, copySequence, copySequence)
	}
}

func (r *copyEpochRig) wantReceiptNamesLiveCopy(t *testing.T, delivery string) {
	t.Helper()
	live := r.liveEpoch(t)
	var copySequence uint64
	held := 0
	for _, msg := range r.stored(t, cievidence.CopiesStream) {
		if envelopeIn(t, msg).SourceEventID == delivery {
			copySequence = msg.Sequence
			held++
		}
	}
	if held != 1 {
		t.Fatalf("%s holds %d copies of %s, want 1", cievidence.CopiesStream, held, delivery)
	}
	all := r.receipts(t)
	var mine []contracts.GitHubCIReceipt
	for _, receipt := range all {
		if receipt.DeliveryGUID == delivery {
			mine = append(mine, receipt)
		}
	}
	requireCICopyReceiptPair(t, mine, delivery, live, copySequence)
	for _, other := range all {
		if other.DeliveryGUID != delivery && other.CopyAccepted && other.RawEpoch == live && other.RawSequence == copySequence {
			t.Errorf("the accepted receipts of %s and %s both name copy %d under epoch %d", delivery, other.DeliveryGUID, copySequence, live)
		}
	}
}

// wantNoReceipt fails if a receipt of delivery is stored.
func (r *copyEpochRig) wantNoReceipt(t *testing.T, delivery string) {
	t.Helper()
	for _, receipt := range r.receipts(t) {
		if receipt.DeliveryGUID == delivery {
			t.Fatalf("a 503 stored the receipt of %s: copy %d under epoch %d", delivery, receipt.RawSequence, receipt.RawEpoch)
		}
	}
}

func TestCICopyWebhookReceiptKeepsTheEpochOfAnUnchangedStream(t *testing.T) {
	t.Parallel()
	rig := newCopyEpochRig(t)
	for range 3 {
		delivery := uuid.NewString()
		if code := rig.deliver(t, delivery); code != http.StatusOK {
			t.Fatalf("delivery %s to an unchanged copy stream answered HTTP %d, want 200", delivery, code)
		}
		rig.wantReceiptNamesLiveCopy(t, delivery)
	}
}

func TestCICopyWebhookAsksAgainForTheLeaderOfTheCopyStream(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	member := testnats.StartLeaderlessMember(t, url, "ENVOY_CI_COPIES")
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	rig := newCopyEpochRigOver(t, url, member.URL(), heldClient(t)...)
	member.Answers(testnats.AnswersFirst, testnats.AnswersNever)
	delivery := uuid.NewString()
	if code := rig.deliver(t, delivery); code != http.StatusOK {
		t.Fatalf("delivery %s answered HTTP %d where a server that knows no leader of ENVOY_CI_COPIES answers before the leader, want 200", delivery, code)
	}
	rig.wantReceiptNamesLiveCopy(t, delivery)
}

// In GRAPH's run at 8b7787b9 (INFRA-9991), right after ENVOY_CI_COPIES was recreated, 1 of 16
// webhooks got a 200 whose receipt put the new stream's sequence 1 under the old stream's
// epoch, while both advisory subscriptions were in place: the listener had not yet handled the
// advisories when it read its cached epoch. Holding the identity's lock keeps that window open.
func TestCICopyWebhookAfterRecreationNamesTheStreamThatHoldsTheCopy(t *testing.T) {
	t.Parallel()
	rig := newCopyEpochRig(t)
	first := uuid.NewString()
	if code := rig.deliver(t, first); code != http.StatusOK {
		t.Fatalf("delivery before the recreation answered HTTP %d, want 200", code)
	}
	rig.wantReceiptNamesLiveCopy(t, first)
	old := rig.identity.Load()

	rig.identity.mu.Lock()
	held := true
	t.Cleanup(func() {
		if held {
			rig.identity.mu.Unlock()
		}
	})
	replaced := rig.replaceCopies(t)
	second := uuid.NewString()
	code := rig.deliver(t, second)
	if code == http.StatusOK {
		rig.wantReceiptNamesLiveCopy(t, second)
	}
	if code != http.StatusServiceUnavailable {
		t.Fatalf("delivery right after the recreation, with its advisories waiting, answered HTTP %d, want 503", code)
	}
	rig.wantNoReceipt(t, second)
	if cached := rig.identity.Load(); cached != old {
		t.Fatalf("a read that did not hold the lock stored epoch %d over %d", cached, old)
	}
	held = false
	rig.identity.mu.Unlock()
	testwait.Eventually(t, "the recreation's advisories to install the new epoch", func() bool { return rig.identity.Load() == replaced })
	if code := rig.deliver(t, second); code != http.StatusOK {
		t.Fatalf("GitHub's redelivery of %s answered HTTP %d, want 200", second, code)
	}
	rig.wantReceiptNamesLiveCopy(t, second)
}

// GRAPH's run at 8b7787b9 (INFRA-9991) with the delete subscription removed: 16 of 16 webhooks
// right after a recreation got a 200 whose receipt put the new stream's sequence 1 under the old
// stream's epoch; with both subscriptions removed, 1 of 1. Where the create advisory still
// arrives, it refreshes the cache at a time the test cannot hold, so this removes both
// subscriptions: the cache names the old stream when the delivery arrives, as in those runs.
func TestCICopyWebhookAfterARecreationNoAdvisoryReported(t *testing.T) {
	t.Parallel()
	rig := newCopyEpochRig(t)
	first := uuid.NewString()
	if code := rig.deliver(t, first); code != http.StatusOK {
		t.Fatalf("delivery before the recreation answered HTTP %d, want 200", code)
	}
	rig.wantReceiptNamesLiveCopy(t, first)
	old := rig.identity.Load()
	for _, sub := range rig.identity.subs {
		if err := sub.Unsubscribe(); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.listener.Flush(); err != nil {
		t.Fatal(err)
	}
	replaced := rig.replaceCopies(t)
	if cached := rig.identity.Load(); cached != old {
		t.Fatalf("with no advisory subscription the cached epoch moved from %d to %d", old, cached)
	}
	second := uuid.NewString()
	code := rig.deliver(t, second)
	if code == http.StatusOK {
		rig.wantReceiptNamesLiveCopy(t, second)
	}
	if code != http.StatusServiceUnavailable {
		t.Fatalf("delivery right after a recreation no advisory reported answered HTTP %d, want 503", code)
	}
	rig.wantNoReceipt(t, second)
	if cached := rig.identity.Load(); cached != replaced {
		t.Fatalf("the read after the acknowledgement left the cached epoch at %d, want the new stream's %d", cached, replaced)
	}
	if code := rig.deliver(t, second); code != http.StatusOK {
		t.Fatalf("GitHub's redelivery of %s answered HTTP %d, want 200", second, code)
	}
	rig.wantReceiptNamesLiveCopy(t, second)
}
