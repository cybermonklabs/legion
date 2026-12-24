//go:build natslive

package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A direct multi-last answers every subject asked and its end of batch, or no values: a subject
// with no message ends with the end of batch, and a chunk with none up to up_to_seq with the
// server's "404 No Results", neither of them a failed load; the server's "404 Message Not Found",
// its answer where a message it resolved failed to load, which a proxy answers here, is
// ErrDirectLoadFailed.
func TestDirectMultiLastRequiresExactlyItsSubjectsAndTerminator(t *testing.T) {
	t.Parallel()
	client, js := subjectStream(t, "SNAPSHOT", "snapshot.>")
	storeMessage(t, js, "snapshot.a", nil, "A")
	witness := storeMessage(t, js, "snapshot.checkpoint", nil, "W")
	ctx := testwait.Context(t)
	values, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 64<<20)
	if err != nil || len(values) != 2 || string(values["snapshot.a"].Data) != "A" || values["snapshot.checkpoint"].Sequence != witness {
		t.Fatalf("complete chunk = %+v, %v", values, err)
	}
	if values, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.missing", "snapshot.checkpoint"}, witness, 64<<20); err == nil || values != nil || errors.Is(err, ErrDirectLoadFailed) {
		t.Fatalf("missing subject = %+v, %v; want no partial values, and no failed load", values, err)
	}
	if values, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.missing"}, witness, 64<<20); err == nil || values != nil || errors.Is(err, ErrDirectLoadFailed) {
		t.Fatalf("no message up to the witness = %+v, %v; want no values, and no failed load", values, err)
	}
	if _, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.*"}, witness, 64<<20); err == nil {
		t.Fatal("wildcard accepted as an exact subject")
	}
	if values, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 1); err == nil || values != nil {
		t.Fatalf("byte-cut chunk = %+v, %v", values, err)
	}
	proxy := testnats.StartProxy(t, testnats.URL(t))
	reader := &Client{Conn: testnats.Connect(t, proxy.URL())}
	proxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET.SNAPSHOT", "", 1)
	if values, err := reader.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 64<<20); !errors.Is(err, ErrDirectLoadFailed) || values != nil {
		t.Fatalf("failed load = %+v, %v; want no values and ErrDirectLoadFailed", values, err)
	}
}

// The real server's 100,000-subject page size is not replaced with a test cap.
func TestSnapshotListingChecksEveryRealServerPage(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, js := streamOn(t, uri, jetstream.StreamConfig{
		Name: "PAGED_SNAPSHOT", Subjects: []string{"snapshot.>"}, Storage: jetstream.MemoryStorage,
		Metadata: map[string]string{StreamIDMetadataKey: "paged-snapshot"},
	})
	ctx := testwait.Context(t)
	for i := range 100001 {
		if _, err := js.PublishAsync(fmt.Sprintf("snapshot.%06d", i), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	floor := storeMessage(t, js, "snapshot.checkpoint", nil, "W")
	proxy := testnats.StartProxy(t, uri)
	conn := testnats.Connect(t, proxy.URL())
	reader := &Client{Conn: conn}
	stale := proxy.StaleAnswers("$JS.API.STREAM.INFO.PAGED_SNAPSHOT", `"offset":100000`, 1, testnats.Answer{Data: []byte(`{"total":100002,"offset":100000,"config":{"metadata":{"envoy_stream_id":"paged-snapshot"}},"state":{"last_seq":1,"subjects":{"snapshot.100000":1,"snapshot.checkpoint":1}}}`)})
	if values, err := reader.StreamSubjectsAt(ctx, "PAGED_SNAPSHOT", "snapshot.>", "paged-snapshot", floor); err == nil || values != nil {
		t.Fatalf("stale later page = %d values, %v", len(values), err)
	}
	testwait.Receive(t, "a stale second page", stale.Replaced())
	values, err := reader.StreamSubjectsAt(ctx, "PAGED_SNAPSHOT", "snapshot.>", "paged-snapshot", floor)
	if err != nil || len(values) != 100002 {
		t.Fatalf("healthy pages = %d, %v", len(values), err)
	}
}
