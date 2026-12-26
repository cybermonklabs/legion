//go:build natslive

package bus

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A direct multi-last answers every subject asked and its end of batch, or no values. A store that
// holds less than was asked is a short answer (ErrDirectShortAnswer): a subject with no message
// ends with the end of batch, and a chunk with none up to up_to_seq with the server's "404 No
// Results". The server's "404 Message Not Found", its answer where a message it resolved failed to
// load, is ErrDirectLoadFailed; an answer cut at its byte bound and a message the read did not ask
// for are neither. A proxy answers the last two kinds here.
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
	marked := func(what string, values map[string]SubjectMessage, err, want error) {
		t.Helper()
		if err == nil || values != nil {
			t.Fatalf("%s = %+v, %v; want no values and an error", what, values, err)
		}
		for _, mark := range []error{ErrDirectShortAnswer, ErrDirectLoadFailed} {
			if errors.Is(err, mark) != (mark == want) {
				t.Fatalf("%s answered %v, which is %t to errors.Is %v; want it marked %v alone", what, err, errors.Is(err, mark), mark, want)
			}
		}
	}
	values, err = client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.missing", "snapshot.checkpoint"}, witness, 64<<20)
	marked("missing subject", values, err, ErrDirectShortAnswer)
	values, err = client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.missing"}, witness, 64<<20)
	marked("no message up to the witness", values, err, ErrDirectShortAnswer)
	if _, err := client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.*"}, witness, 64<<20); err == nil {
		t.Fatal("wildcard accepted as an exact subject")
	}
	values, err = client.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 1)
	marked("byte-cut chunk", values, err, nil)
	proxy := testnats.StartProxy(t, testnats.URL(t))
	reader := &Client{Conn: testnats.Connect(t, proxy.URL())}
	proxy.NoMessageAnswers(t, "$JS.API.DIRECT.GET.SNAPSHOT", "", 1)
	values, err = reader.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 64<<20)
	marked("failed load", values, err, ErrDirectLoadFailed)
	unasked := fmt.Sprintf("NATS/1.0\r\nNats-Stream: SNAPSHOT\r\nNats-Subject: snapshot.unasked\r\nNats-Sequence: 1\r\nNats-Time-Stamp: %s\r\n\r\n", time.Now().UTC().Format(time.RFC3339Nano))
	proxy.StaleAnswers("$JS.API.DIRECT.GET.SNAPSHOT", "", 1, testnats.Answer{Header: []byte(unasked), Data: []byte("U")})
	values, err = reader.DirectMultiLast(ctx, "SNAPSHOT", []string{"snapshot.a", "snapshot.checkpoint"}, witness, 64<<20)
	marked("a message the read did not ask for", values, err, nil)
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
