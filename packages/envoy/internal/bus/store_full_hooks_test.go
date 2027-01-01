//go:build testhooks

package bus

import (
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
		WithRequestExpiry(func(time.Time) (<-chan struct{}, func()) { return make(chan struct{}), nil }))...)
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
