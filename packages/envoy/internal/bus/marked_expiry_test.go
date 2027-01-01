package bus

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// keptNoticesStore makes ENVOY_KEPT_NOTICES from its declared row, with one copy and a byte limit
// the test server holds, beside the notification stream a listener's client owns. The client's
// message ids are its logical ones: no message-id key, so a stored id is the longest it can be.
func keptNoticesStore(t *testing.T) (*Client, context.Context, topology.Store) {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()),
		WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	i := slices.IndexFunc(topology.Declared(), func(row topology.Store) bool { return row.Name() == topology.KeptNoticesStream })
	if i < 0 {
		t.Fatalf("the topology declares no %s", topology.KeptNoticesStream)
	}
	row := topology.Declared()[i]
	config := row.Config()
	config.Replicas, config.MaxBytes = 1, 64<<20
	if _, err := client.JS().AddStream(&config); err != nil {
		t.Fatalf("make %s from its row: %v", config.Name, err)
	}
	return client, ctx, row
}

// TestTheLargestMarkedNoticeTakesItsRowsSize stores the largest marked expiry notice a listener
// writes, through the bus's own publish, on a store made from the ENVOY_KEPT_NOTICES row, and reads
// how many bytes the store holds after it. The notice has a 64-character role, a dedupe key of
// publish. and a 128-character idempotency key, 20-digit sequences, a 36-character event id, the
// source event id of a delivery's copy, the longest keep_for (2h59m0s), and the 32-character id the
// bus gives the notification stream as its source_stream_id; its message id is
// envoy.marked-expiry.v1.<stream id>.envoy.kept-expired.<role>.<sequence>. The bytes must be at most
// topology.MarkedExpiryLargestBytes, which sizes the row, and within 8 bytes of it, so the constant
// cannot drift high; the row's marked load must record the same size.
func TestTheLargestMarkedNoticeTakesItsRowsSize(t *testing.T) {
	t.Parallel()
	client, ctx, row := keptNoticesStore(t)
	recorded := ""
	for _, load := range row.Limit.Loads {
		if load.Kind == "marked expiry notices" {
			recorded = load.Size.Value
		}
	}
	if recorded != strconv.Itoa(topology.MarkedExpiryLargestBytes) {
		t.Errorf("the row's marked expiry load records %q bytes, want topology.MarkedExpiryLargestBytes, %d", recorded, topology.MarkedExpiryLargestBytes)
	}
	streamID, err := client.StreamID(ctx)
	if err != nil || len(streamID) != 32 {
		t.Fatalf("the notification stream's id is %q (%v), want the 32 characters the bus gives a stream", streamID, err)
	}
	role := strings.Repeat("r", 64)
	const sequence = uint64(18446744073709551615)
	const at = int64(1798000000000)
	notice := KeptCopyExpiry{
		EventID: strings.Repeat("e", 36), SourceEventID: "dispatch-post:comment:" + strings.Repeat("u", 36), Role: role,
		Attempt: 99, DedupeKey: PublishDedupePrefix + strings.Repeat("k", 128), Sequence: sequence,
		KeptAt: at, DroppedAt: at, ForwardUnconfirmed: true, KeepFor: (179 * time.Minute).String(),
		DeferredForOrdinaryHolder: true,
	}
	if err := client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the largest marked notice: %v", err)
	}
	stored, err := client.JS().GetLastMsg(topology.KeptNoticesStream, topology.MarkedExpirySubject, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the marked notice back: %v", err)
	}
	if want := "envoy.marked-expiry.v1." + streamID + "." + KeptExpiryMsgID(role, sequence); stored.Header.Get(nats.MsgIdHdr) != want {
		t.Fatalf("the marked notice is stored under message id %q, want %q", stored.Header.Get(nats.MsgIdHdr), want)
	}
	var read KeptCopyExpiry
	if err := json.Unmarshal(stored.Data, &read); err != nil || read.SourceStreamID != streamID || !read.DeferredForOrdinaryHolder {
		t.Fatalf("the stored marked notice is %s (%v), want source_stream_id %q and the deferred mark", stored.Data, err, streamID)
	}
	info, err := client.JS().StreamInfo(topology.KeptNoticesStream, nats.Context(ctx))
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("read %s: %+v (%v), want the one notice", topology.KeptNoticesStream, info, err)
	}
	got := info.State.Bytes
	t.Logf("the largest marked notice takes %d bytes; the row sizes it at %d", got, topology.MarkedExpiryLargestBytes)
	const margin = 8
	if got > topology.MarkedExpiryLargestBytes || got+margin <= topology.MarkedExpiryLargestBytes {
		t.Errorf("the largest marked notice takes %d bytes, want at most topology.MarkedExpiryLargestBytes, %d, and more than %d",
			got, topology.MarkedExpiryLargestBytes, topology.MarkedExpiryLargestBytes-margin)
	}
}

// TestEachDurableOfTheKeptNoticesStoreReadsOnlyItsOwnFamily makes ENVOY_KEPT_NOTICES and its
// declared durable of the marked expiry notices from the row, and a durable of the kept notices with
// cybermonklabs/legion#13421's filter (envoy.kept.notices.>). It stores a kept notice, a marked
// notice through the listener's publish, then another kept notice. Dispatch's marked durable must
// deliver the marked notice alone (ReadMarkedExpiries), and the kept notices' durable the two kept
// notices alone, so neither reader takes, and acknowledges, a notice of the other's family.
func TestEachDurableOfTheKeptNoticesStoreReadsOnlyItsOwnFamily(t *testing.T) {
	t.Parallel()
	client, ctx, row := keptNoticesStore(t)
	if len(row.Consumers) != 1 || row.Consumers[0].Config.Durable != topology.MarkedExpiryDurable {
		t.Fatalf("the row declares the consumers %+v, want Dispatch's marked durable alone", row.Consumers)
	}
	marked := row.Consumers[0].Config
	if _, err := client.JS().AddConsumer(topology.KeptNoticesStream, &marked, nats.Context(ctx)); err != nil {
		t.Fatalf("make %s from its row: %v", marked.Durable, err)
	}
	kept := nats.ConsumerConfig{Durable: topology.KeptNoticesDurable, FilterSubject: topology.KeptNoticesSubjects,
		AckPolicy: nats.AckExplicitPolicy, MaxDeliver: -1, AckWait: 2 * time.Minute}
	if _, err := client.JS().AddConsumer(topology.KeptNoticesStream, &kept, nats.Context(ctx)); err != nil {
		t.Fatalf("make %s: %v", kept.Durable, err)
	}
	storeKept := func(name string) {
		t.Helper()
		subject := topology.KeptNoticesSubjectPrefix + name
		if ack, err := client.JS().Publish(subject, []byte(name), nats.ExpectStream(topology.KeptNoticesStream), nats.Context(ctx)); err != nil || ack.Stream != topology.KeptNoticesStream {
			t.Fatalf("store a kept notice on %s: %+v (%v)", subject, ack, err)
		}
	}
	storeKept("x")
	notice := KeptCopyExpiry{EventID: "dispatch-41", SourceEventID: "41", Role: "reviewer", Attempt: 3, DedupeKey: "dispatch-41",
		Sequence: 7, KeptAt: 1798000000000, DroppedAt: 1798003600000, DeferredForOrdinaryHolder: true}
	if err := client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the marked notice: %v", err)
	}
	storeKept("y")

	deliveries, err := client.ReadMarkedExpiries(ctx, 10)
	if err != nil {
		t.Fatalf("read Dispatch's marked durable: %v", err)
	}
	var subjects []string
	for _, delivery := range deliveries {
		subjects = append(subjects, delivery.Notice.Subject)
	}
	if len(deliveries) != 1 || deliveries[0].Notice.Subject != topology.MarkedExpirySubject {
		t.Fatalf("Dispatch's marked durable delivered notices on %v, want the one marked notice on %s", subjects, topology.MarkedExpirySubject)
	}
	var read KeptCopyExpiry
	if err := json.Unmarshal(deliveries[0].Notice.Data, &read); err != nil || read.EventID != notice.EventID || !read.DeferredForOrdinaryHolder {
		t.Fatalf("Dispatch's marked durable delivered %s (%v), want the marked notice of event %s", deliveries[0].Notice.Data, err, notice.EventID)
	}
	if err := deliveries[0].Ack(ctx); err != nil {
		t.Fatalf("acknowledge the marked notice: %v", err)
	}
	if again, err := client.ReadMarkedExpiries(ctx, 10); err != nil || len(again) != 0 {
		t.Fatalf("Dispatch's marked durable delivered %d more notices (%v) after the marked one, want none", len(again), err)
	}

	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.Consumer(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurable)
	if err != nil {
		t.Fatalf("open %s: %v", topology.KeptNoticesDurable, err)
	}
	batch, err := consumer.FetchNoWait(10)
	if err != nil {
		t.Fatalf("fetch from %s: %v", topology.KeptNoticesDurable, err)
	}
	var keptSubjects []string
	for msg := range batch.Messages() {
		keptSubjects = append(keptSubjects, msg.Subject())
	}
	if err := batch.Error(); err != nil {
		t.Fatalf("fetch from %s: %v", topology.KeptNoticesDurable, err)
	}
	if want := []string{topology.KeptNoticesSubjectPrefix + "x", topology.KeptNoticesSubjectPrefix + "y"}; !slices.Equal(keptSubjects, want) {
		t.Fatalf("the kept notices' durable delivered notices on %v, want %v and no marked notice", keptSubjects, want)
	}
}
