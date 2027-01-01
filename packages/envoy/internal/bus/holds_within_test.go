package bus

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// HoldsWithin finds an envelope the stream holds on its subject by its message id, among the
// messages stored there in the span it is given, and reads past the other envelopes stored there
// first. An envelope it was never sent, and one stored before or after the span, it does not find.
func TestHoldsWithinFindsAStoredEnvelopeByItsIDInItsSpanAlone(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subject := "notifications.github.holds-" + uuid.NewString()[:8] + ".repo.body"
	envelope := func() contracts.Envelope {
		key := uuid.NewString()
		return contracts.Envelope{
			EventID:        key,
			Source:         "github",
			Topic:          subject,
			DedupeKey:      "github." + key,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "a body copy",
			TraceID:        "trace-" + key,
		}
	}
	ctx := testwait.Context(t)
	before := time.Now()
	other, held, unsent := envelope(), envelope(), envelope()
	for _, item := range []contracts.Envelope{other, held} {
		if _, err := client.PublishAckWithin(ctx, item); err != nil {
			t.Fatalf("publish %s: %v", item.DedupeKey, err)
		}
	}
	after := time.Now()
	for _, row := range []struct {
		name         string
		item         contracts.Envelope
		since, until time.Time
		want         bool
	}{
		{"the envelope stored second, its span around both", held, before.Add(-time.Minute), after.Add(time.Minute), true},
		{"an envelope never sent", unsent, before.Add(-time.Minute), after.Add(time.Minute), false},
		{"a span that starts after the envelope was stored", held, after.Add(time.Minute), after.Add(2 * time.Minute), false},
		{"a span that ends before the envelope was stored", held, before.Add(-2 * time.Minute), before.Add(-time.Minute), false},
	} {
		got, err := client.HoldsWithin(ctx, row.item, row.since, row.until)
		if err != nil || got != row.want {
			t.Errorf("%s: HoldsWithin = %t, %v; want %t", row.name, got, err, row.want)
		}
	}
}

func TestAHeldPublishReadsTheStoredEnvelopeByItsExactKeys(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	key := uuid.NewString()
	item := contracts.Envelope{EventID: "stored-" + key, Source: "github", SourceEventID: key, Topic: "notifications.github.held-" + key[:8] + ".repo.body",
		DedupeKey: "github." + key, IssuedAt: contracts.NowMillis(), PayloadSummary: "a body copy", TraceID: "trace-" + key}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	stored := append(bytes.TrimSuffix(data, []byte("}")), `,"Dedupe_Key":"another"}`...)
	if _, err := client.JS().Publish(item.Topic, stored, nats.MsgId(StoredMsgID(item)), nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if held, err := client.HoldsWithin(ctx, item, time.Now().Add(-time.Minute), time.Now().Add(time.Minute)); err != nil || !held {
		t.Fatalf("a message stored with a second dedupe key is held: %t, %v; want true", held, err)
	}
	again := item
	again.EventID = "again-" + key
	held, err := client.PublishHeldWithin(ctx, again, nil)
	if err != nil || held.EventID != item.EventID || held.DedupeKey != item.DedupeKey {
		t.Fatalf("the duplicate of a message stored with a second dedupe key read as %q with key %q, %v; want %q with key %q", held.EventID, held.DedupeKey, err, item.EventID, item.DedupeKey)
	}
}
