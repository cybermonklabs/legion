package bus

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storeFullSeries(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	series := map[string]int64{}
	for _, line := range strings.Split(string(registry.Text(StoreFullRefusalsMetric)), "\n") {
		labels, ok := strings.CutPrefix(line, StoreFullRefusalsMetric+"{")
		if !ok {
			continue
		}
		labels, value, _ := strings.Cut(labels, "} ")
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read %s: %q: %v", StoreFullRefusalsMetric, line, err)
		}
		series[labels] = n
	}
	return series
}

func storeFullLabels(store, method string) string {
	return fmt.Sprintf(`store=%q,method=%q`, store, method)
}

// A fresh registry serves a series at 0 for each declared store and each write that can reach it,
// so a scrape before any refusal already holds the series the first refusal raises.
func TestTheStoreFullCounterServesEachDeclaredStoreAtZero(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	RegisterStoreFullRefusals(registry)
	series := storeFullSeries(t, registry)
	for _, want := range []string{
		storeFullLabels(Stream, storeWritePublish),
		storeFullLabels(Stream, storeWriteWindowRequest),
		storeFullLabels("KV_"+SessionBucket, storeWriteDelete),
		storeFullLabels("KV_"+consumernames.SessionBucket, storeWriteCreate),
		storeFullLabels("KV_"+consumernames.SessionBucket, storeWriteUpdate),
	} {
		if count, served := series[want]; !served || count != 0 {
			t.Fatalf("%s{%s} = %d, served %t; want it served at 0", StoreFullRefusalsMetric, want, count, served)
		}
	}
	if _, served := series[storeFullLabels("KV_"+SessionBucket, storeWritePublish)]; served {
		t.Fatalf("a bucket is served a publish series, which no publish writes")
	}
}

// envoy_store_full_refusals serves each series of envoy_store_full_refusals_total, and no other, at
// the counter's value: at 0 from its registration, and equal to the counter after the client
// counts. Managed Prometheus keeps the first sample it scrapes of a gauge series, where it drops a
// counter's.
func TestTheStoreFullGaugeServesTheCounterUnderEachStoreAndMethod(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	client := &Client{storeFullRefusals: RegisterStoreFullRefusals(registry)}
	requireGauge := func(when string, counted map[string]int64) {
		t.Helper()
		series := storeFullSeries(t, registry)
		for labels, count := range counted {
			if held, ok := series[labels]; !ok || held != count {
				t.Fatalf("%s %s{%s} reads %d, held %t; want %d", when, StoreFullRefusalsMetric, labels, held, ok, count)
			}
		}
		requireGaugeOfCounter(t, when, registry, StoreFullRefusalsGauge, StoreFullRefusalsMetric)
	}
	requireGauge("at its registration,", map[string]int64{storeFullLabels(Stream, storeWritePublish): 0, storeFullLabels("KV_"+SessionBucket, storeWriteDelete): 0})
	client.countStoreFull(Stream, storeWritePublish)
	client.countStoreFull(Stream, storeWritePublish)
	client.countStoreFull("KV_"+SessionBucket, storeWriteDelete)
	requireGauge("after the client counts,", map[string]int64{storeFullLabels(Stream, storeWritePublish): 2, storeFullLabels("KV_"+SessionBucket, storeWriteDelete): 1})
}

// Each write of the client that a full store refuses raises envoy_store_full_refusals_total by one
// under that store and the write's method, and moves no other series: each publish method into the
// notification stream at its message limit, and each bucket write into a bucket at its byte limit.
func TestEachWriteAFullStoreRefusesIsCountedOnceUnderItsStoreAndMethod(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_counted_full_bucket"
		count  = 2
	)
	registry := metrics.New()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithStreamMaxBytes(testStreamMaxBytes),
		WithStoreFullRefusals(RegisterStoreFullRefusals(registry)),
		WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) { return make(chan time.Time), nil }))...)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	info, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.MaxMsgs = count
	if _, err := client.JS().UpdateStream(&config); err != nil {
		t.Fatalf("give the stream a message limit of %d: %v", count, err)
	}
	envelope := func(i int) contracts.Envelope {
		return contracts.Envelope{EventID: fmt.Sprintf("event-%d", i), Source: "test", Topic: fmt.Sprintf("notifications.agent.s%d", i),
			DedupeKey: fmt.Sprintf("counted.%d", i), PayloadSummary: "counted"}
	}
	for i := range count {
		if err := client.Publish(envelope(i)); err != nil {
			t.Fatalf("publish %d of the %d the stream takes: %v", i+1, count, err)
		}
	}
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, MaxBytes: 4 << 10, Storage: nats.FileStorage})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", bucket, err)
	}
	for i := 0; ; i++ {
		if _, err := kv.Put(fmt.Sprintf("fill%04d", i), []byte{1}); err != nil {
			break
		}
		if i == 1<<10 {
			t.Fatalf("the bucket took %d puts, want it full", i)
		}
	}
	ctx := testwait.Context(t)
	holder := contracts.LegacyAgentSubject("ses_counted_full")
	request := envelope(count + 2)
	for _, row := range []struct {
		method, store string
		write         func(t *testing.T) error
	}{
		{storeWritePublish, Stream, func(*testing.T) error { return client.Publish(envelope(count)) }},
		{storeWriteWindowPublish, Stream, func(t *testing.T) error {
			return testwait.Receive(t, "the window's publish", client.WindowUntil(nil).PublishAsync(envelope(count+1)))
		}},
		{storeWriteWindowRequest, Stream, func(t *testing.T) error {
			return testwait.Receive(t, "the window's request", client.WindowUntil(nil).Request(holder, request,
				RequestOptions{MsgID: ForwardMsgID(request.DedupeKey, holder), Timeout: 5 * time.Second}))
		}},
		{storeWritePut, "KV_" + bucket, func(*testing.T) error { _, err := kv.PutWithin(ctx, "new-put", []byte{2}); return err }},
		{storeWriteCreate, "KV_" + bucket, func(*testing.T) error { _, err := kv.Create("new-create", []byte{3}); return err }},
		{storeWriteUpdate, "KV_" + bucket, func(*testing.T) error { _, err := kv.UpdateWithin(ctx, "new-update", []byte{4}, 0); return err }},
		{storeWriteDelete, "KV_" + bucket, func(*testing.T) error { return kv.DeleteWithin(ctx, "never-written") }},
		{storeWritePurge, "KV_" + bucket, func(*testing.T) error { return kv.Purge("never-written") }},
	} {
		t.Run(row.method, func(t *testing.T) {
			before := storeFullSeries(t, registry)
			err := row.write(t)
			if name, full := FullStoreName(err); !full || name != row.store {
				t.Fatalf("%s into the full %s = %v, want ErrStoreFull naming it", row.method, row.store, err)
			}
			after := storeFullSeries(t, registry)
			counted := storeFullLabels(row.store, row.method)
			if _, served := after[counted]; !served {
				t.Fatalf("after %s into the full %s, %s serves no series {%s}", row.method, row.store, StoreFullRefusalsMetric, counted)
			}
			for labels, value := range after {
				want := before[labels]
				if labels == counted {
					want++
				}
				if value != want {
					t.Errorf("after %s into the full %s, %s{%s} = %d, want %d: one count under its store and method, and no other", row.method, row.store, StoreFullRefusalsMetric, labels, value, want)
				}
			}
		})
	}
}

func TestEachSelectionWriteAFullBucketRefusesIsCountedOnce(t *testing.T) {
	t.Parallel()
	const store, held = "KV_" + consumernames.SessionBucket, "ses_full_selection_held"
	uri := testnats.URL(t)
	registry := metrics.New()
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithStoreFullRefusals(RegisterStoreFullRefusals(registry)))...)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	ctx := testwait.Context(t)
	if _, err := consumernames.CreateSessionBucket(ctx, client.Conn, ConnRequester{Conn: client.Conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("make the selection bucket: %v", err)
	}
	selections := client.SelectionStore()
	record := consumernames.Record{Current: "session~AAAAAAAAAAAAAAAAAAAAAA", Start: 1}
	revision, err := selections.Write(ctx, held, record, 0)
	if err != nil {
		t.Fatalf("control: the bucket with room refused the first record: %v", err)
	}
	info, err := client.JS().StreamInfo(store)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxBytes = int64(info.State.Bytes)
	testnats.UpdateStream(t, client.JS(), config)

	longer := record
	longer.Retired = []string{"session~BBBBBBBBBBBBBBBBBBBBBB", "session~CCCCCCCCCCCCCCCCCCCCCC"}
	for _, row := range []struct {
		method, key string
		record      consumernames.Record
		revision    uint64
	}{
		{storeWriteCreate, "ses_full_selection_new", record, 0},
		{storeWriteUpdate, held, longer, revision},
	} {
		before := storeFullSeries(t, registry)
		_, err := selections.Write(ctx, row.key, row.record, row.revision)
		if name, full := FullStoreName(err); !full || name != store || errors.Is(err, consumernames.ErrConflict) {
			t.Fatalf("the %s of %s in the full bucket = %v, want ErrStoreFull naming %s and no conflict", row.method, row.key, err, store)
		}
		counted := storeFullLabels(store, row.method)
		for labels, value := range storeFullSeries(t, registry) {
			want := before[labels]
			if labels == counted {
				want++
			}
			if value != want {
				t.Errorf("after the %s, %s{%s} = %d, want %d: one count under its store and method, and no other", row.method, StoreFullRefusalsMetric, labels, value, want)
			}
		}
	}
	if stands, at, err := selections.Read(ctx, held); err != nil || at != revision || len(stands.Retired) != 0 {
		t.Fatalf("after the refused writes %s reads %+v at revision %d, %v; want the first record at revision %d", held, stands, at, err, revision)
	}
}

func requireStoreFull(t *testing.T, what string, err error, store, description string) {
	t.Helper()
	var apiErr *nats.APIError
	if !errors.Is(err, ErrStoreFull) || errors.Is(err, ErrRefused) || !errors.As(err, &apiErr) ||
		apiErr.ErrorCode != jsStreamStoreFailed || apiErr.Description != description {
		t.Fatalf("%s = %v, want ErrStoreFull matching the server's error %d %q, and no ErrRefused", what, err, jsStreamStoreFailed, description)
	}
	if name, full := FullStoreName(err); !full || name != store {
		t.Fatalf("FullStoreName(%s) = %q, %t, want %q, true", what, name, full, store)
	}
	if _, full := FullStoreName(apiErr); full {
		t.Fatalf("FullStoreName names a store for the server's bare refusal %v", apiErr)
	}
}

// A bucket at its byte limit refuses each write that adds a message, through every write of the
// handle, with ErrStoreFull naming the bucket's stream, which is no ErrStreamFull, and keeps every
// key it took. The fill's values are one byte, so the room left is smaller than any marker, and a
// key never written is the one each refused delete and purge names: a marker that replaces a
// record no smaller than itself is stored in its place.
func TestABucketAtItsByteLimitRefusesEachWriteAsAFullStoreNamingIt(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_full_bucket"
		limit  = 4 << 10
		most   = 1 << 10
	)
	client := testServerClient(t)
	kv, err := EnsureKeyValue(testwait.Context(t), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: bucket, MaxBytes: limit, Storage: nats.FileStorage})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", bucket, err)
	}
	key := func(i int) string { return fmt.Sprintf("k%04d", i) }
	value := func(i int) []byte { return []byte{byte('a' + i%26)} }
	stored := 0
	var full error
	for ; stored < most; stored++ {
		if _, full = kv.Put(key(stored), value(stored)); full != nil {
			break
		}
	}
	if stored == 0 || stored == most {
		t.Fatalf("%d of %d puts stored within %d bytes, want the bucket to fill part way", stored, most, limit)
	}
	store := "KV_" + bucket
	requireStoreFull(t, fmt.Sprintf("put %d into the full bucket", stored), full, store, maxBytesExceeded)
	if errors.Is(full, ErrStreamFull) || !strings.Contains(full.Error(), "bucket "+bucket+" is full") {
		t.Fatalf("the full bucket's refusal %v names the notification stream, or not the bucket", full)
	}
	before, err := client.JS().StreamInfo(store)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}

	const unwritten = "never-written"
	ctx := testwait.Context(t)
	_, putString := kv.PutString(key(most+1), "b")
	_, create := kv.Create(key(most+2), value(2))
	_, update := kv.Update(key(most+6), value(6), 0)
	_, putWithin := kv.PutWithin(ctx, key(most+3), value(3))
	_, createWithin := kv.CreateWithin(ctx, key(most+4), value(4))
	_, updateWithin := kv.UpdateWithin(ctx, key(most+5), value(5), 0)
	for _, write := range []struct {
		name string
		err  error
	}{
		{"a put string of a new key", putString},
		{"a create of a new key", create},
		{"an update of a new key at revision 0", update},
		{"a put of a new key under a context", putWithin},
		{"a create of a new key under a context", createWithin},
		{"an update of a new key under a context", updateWithin},
		{"a delete of a key the bucket holds no record of", kv.Delete(unwritten)},
		{"a delete under a context of a key the bucket holds no record of", kv.DeleteWithin(ctx, unwritten)},
		{"a purge of a key the bucket holds no record of", kv.Purge(unwritten)},
	} {
		requireStoreFull(t, write.name, write.err, store, maxBytesExceeded)
	}
	after, err := client.JS().StreamInfo(store)
	if err != nil {
		t.Fatalf("read the bucket's stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("the bucket's stream after the refusals = %+v, want the state before them, %+v", after.State, before.State)
	}
	for i := range stored {
		entry, err := kv.Get(key(i))
		if err != nil {
			t.Fatalf("read key %s back: %v", key(i), err)
		}
		if !bytes.Equal(entry.Value(), value(i)) {
			t.Fatalf("key %s reads %q, want %q", key(i), entry.Value(), value(i))
		}
	}
}

// The notification stream at its message limit, with discard new and a byte limit far above its
// fill, refuses one more publish as the full stream, ErrStoreFull named Stream, matching the
// server's "maximum messages exceeded", and keeps every message it stored.
func TestAStreamAtItsCountLimitRefusesAPublishAsTheFullStream(t *testing.T) {
	t.Parallel()
	const count = 4
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithStreamMaxBytes(testStreamMaxBytes))...)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	js := client.JS()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.MaxMsgs = count
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("give the stream a message limit of %d: %v", count, err)
	}
	envelope := func(i int) contracts.Envelope {
		return contracts.Envelope{
			EventID:        fmt.Sprintf("event-%d", i),
			Source:         "test",
			Topic:          fmt.Sprintf("notifications.agent.s%d", i),
			DedupeKey:      fmt.Sprintf("count.%d", i),
			PayloadSummary: "counted",
		}
	}
	for i := range count {
		if err := client.Publish(envelope(i)); err != nil {
			t.Fatalf("publish %d of the %d the stream takes: %v", i+1, count, err)
		}
	}
	before, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if before.Config.Discard != nats.DiscardNew || before.State.Msgs != count || before.State.Bytes*16 > uint64(before.Config.MaxBytes) {
		t.Fatalf("the stream holds %d messages, %d bytes of %d, discard %v; want %d far below the byte limit, discard new",
			before.State.Msgs, before.State.Bytes, before.Config.MaxBytes, before.Config.Discard, count)
	}

	full := client.Publish(envelope(count))
	requireStoreFull(t, "a publish past the stream's message limit", full, Stream, maxMsgsExceeded)
	if !errors.Is(full, ErrStreamFull) {
		t.Fatalf("a publish past the stream's message limit = %v, want ErrStreamFull", full)
	}
	after, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream again: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("stream state after the refusal = %+v, want the state before it, %+v", after.State, before.State)
	}
}
