package buckets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold"
)

// shortRequestBound sets the restore's request bound to bound for the test.
func shortRequestBound(t *testing.T, bound time.Duration) {
	t.Helper()
	saved := restoreRequest
	restoreRequest = bound
	t.Cleanup(func() { restoreRequest = saved })
}

// readBackBound is the request bound of the read-back rows: shorter than the restore's own, and
// longer than nats.go's 5 s default, so a delete that waited only that default, its bound not
// reaching the request (nats.go's DeleteStream reads its bound from the call's options alone,
// getJSContextOpts), returns before the bound and fails each row.
const readBackBound = 8 * time.Second

// A restore's delete whose answer never comes is sent once and not again; the stream is read back
// after the restore's request bound. Here the delete reaches the hub, which deletes the stream, and
// only its answer is kept from the command: the read finds the stream gone, and the restore goes on.
func TestARestoresUnansweredDeleteThatLandedReadsTheStreamGone(t *testing.T) {
	shortRequestBound(t, readBackBound)
	stream := "KV_delete_landed"
	relay := &answerRelay{dropAnswer: true}
	relayed, direct := relayedStream(t, stream, relay)

	start := time.Now()
	err := deleteNow(context.Background(), relayed, stream, "delete the leftover of a cut restore of "+stream)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("a delete that landed, its answer kept back = %v, want the restore to go on", err)
	}
	if took < readBackBound {
		t.Fatalf("the delete returned after %s, before its %s bound: the answer was not kept back, or the bound did not reach the request", took.Round(time.Millisecond), readBackBound)
	}
	if sent := relay.requests.Load(); sent != 1 {
		t.Fatalf("the delete was sent %d times, want once", sent)
	}
	if streamThere(t, direct, stream) {
		t.Fatalf("%s is still there", stream)
	}
}

// A restore's delete that never reaches the hub, so no answer comes and the stream stays, is
// UNKNOWN naming the stream once the read back, after the restore's request bound, finds it still
// there, and the stop is one that may have left the stream (leftoverRemains), which restoreAll
// records as perhaps left. The delete is sent once.
func TestARestoresUnansweredDeleteOfAStreamStillThereIsUnknown(t *testing.T) {
	shortRequestBound(t, readBackBound)
	stream := "KV_delete_lost"
	relay := &answerRelay{dropRequest: true}
	relayed, direct := relayedStream(t, stream, relay)

	start := time.Now()
	err := deleteNow(context.Background(), relayed, stream, "delete the leftover of a cut restore of "+stream)
	took := time.Since(start)
	var unknown *writerhold.Unknown
	if !errors.As(err, &unknown) || !strings.Contains(err.Error(), stream+" is still there") {
		t.Fatalf("a delete with no answer of a stream still there = %v, want UNKNOWN naming %s still there", err, stream)
	}
	if took < readBackBound {
		t.Fatalf("the delete gave up after %s, before its %s bound", took.Round(time.Millisecond), readBackBound)
	}
	var remains *leftoverRemains
	if !errors.As(err, &remains) {
		t.Fatalf("the UNKNOWN delete %v is not marked as one that may have left the stream", err)
	}
	if sent := relay.requests.Load(); sent != 1 {
		t.Fatalf("the delete was sent %d times, want once", sent)
	}
	if !streamThere(t, direct, stream) {
		t.Fatalf("%s is gone: the relay let the delete through", stream)
	}
}
