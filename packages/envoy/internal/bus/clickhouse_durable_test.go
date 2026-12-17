package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A stream owner creates ClickHouse's durable once, with its declared configuration
// (ClickHouseDurableConfig): a pull consumer over the filters the stream carries, explicit
// acknowledgements, 10,000 pending and 60 s to acknowledge. Asked again, it creates nothing. A
// durable that differs is left as it is, and named at WARN with the setting that differs.
//
// It fails on a build with no ClickHouse durable (main), where neither the declaration nor the
// ensure exists.
func TestClickHouseDurableIsCreatedOnceAndLeftAsItIs(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	logs := captureLogs()
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()), WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable: %v", err)
	}
	info, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	want := ClickHouseDurableConfig()
	if len(want.FilterSubjects) == 0 {
		t.Fatal("the declaration filters no subject the stream carries")
	}
	got := info.Config
	if !slices.Equal(slices.Sorted(slices.Values(got.FilterSubjects)), slices.Sorted(slices.Values(want.FilterSubjects))) ||
		got.DeliverSubject != "" || got.AckPolicy != nats.AckExplicitPolicy || got.MaxAckPending != 10000 || got.AckWait != 60*time.Second {
		t.Fatalf("the durable was created as %+v, want %+v", got, want)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the durable again: %v", err)
	}
	if created := logs.recordsWithMsg(t, "created ClickHouse's durable"); len(created) != 1 {
		t.Fatalf("the durable was created %d times, want once", len(created))
	}
	changed := got
	changed.MaxAckPending = 5
	if _, err := client.JS().UpdateConsumer(Stream, &changed); err != nil {
		t.Fatalf("change the durable: %v", err)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatalf("ensure the changed durable: %v", err)
	}
	info, err = client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatalf("read the changed durable: %v", err)
	}
	if info.Config.MaxAckPending != 5 {
		t.Fatalf("the ensure changed the durable back: max_ack_pending %d", info.Config.MaxAckPending)
	}
	warned := logs.recordsWithMsg(t, "ClickHouse's durable differs from this build's declaration and is left as it is")
	if len(warned) != 1 || !slices.Contains(toStrings(warned[0]["differs"]), "max_ack_pending") {
		t.Fatalf("the differing durable was logged %v, want one WARN naming max_ack_pending", warned)
	}
}

// toStrings is a decoded JSON array of strings, or nil.
func toStrings(value any) []string {
	items, _ := value.([]any)
	var strings []string
	for _, item := range items {
		if s, ok := item.(string); ok {
			strings = append(strings, s)
		}
	}
	return strings
}
