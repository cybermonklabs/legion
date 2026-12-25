//go:build natslive

package catchup_test

import (
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A pass whose read of one context's keys fails with an error other than "no message" logs that
// context, goes on with the other context it met, and keeps the failed one for the next pass under
// the same bucket identity. Two contexts are retired more than 72 hours before the replica's clock,
// and the replica's storage connection answers each read of the first one's keys as a request that
// timed out. The pass logs the warning naming the first context, deletes the second's text and
// head, and leaves the first's. The next pass, at a refresh age past every key's age, meets no key
// by its age and reads the first context's keys again. The pass after it, at the collection's own
// ages, deletes the first context's text and head.
func TestAPassThatCannotReadAContextsKeysCollectsTheOtherAndTheNextPassMeetsItAgain(t *testing.T) {
	const failedTopic, collectedTopic = "notifications.test.collect.unread", "notifications.test.collect.read"
	const unreadLine = "catch-up's collection pass could not read a context's keys; the next pass meets it again"
	r := newRig(t, rigConfig{})
	logs := &logtest.Recorder{}
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, logger: slog.New(logs)})
	failed, collected := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	failed.registered(failedTopic)
	failed.retired()
	collected.registered(collectedTopic)
	collected.retired()
	ckey, err := native.ContextCkey(failed.sid, failed.ctx)
	if err != nil {
		t.Fatal(err)
	}
	filter := "$KV." + native.ContextRecordsBucket + "." + ckey + ".>"
	var cut atomic.Bool
	var reads atomic.Int64
	cut.Store(true)
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream != catchuptest.ContextRecordsStream || read.Subject != filter {
			return leader()
		}
		reads.Add(1)
		if cut.Load() {
			return bus.SubjectMessage{}, natsgo.ErrTimeout
		}
		return leader()
	}))
	clock.advance(73 * time.Hour)
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	if err := collector.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("the pass whose read of %s's keys failed answered %v, want it to go on past that context", failed.ctx, err)
	}
	named, other := 0, 0
	for _, record := range logs.Records() {
		if record.Message != unreadLine {
			continue
		}
		attrs := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.Any()
			return true
		})
		cause, _ := attrs["error"].(error)
		if attrs["session"] == failed.sid && attrs["context"] == failed.ctx && errors.Is(cause, natsgo.ErrTimeout) {
			named++
		} else {
			other++
		}
	}
	if named != 1 || other != 0 {
		t.Errorf("the pass logged %q %d times naming %s.%s and its read's timeout, and %d times otherwise; want once naming it, and no other", unreadLine, named, failed.sid, failed.ctx, other)
	}
	headMarked(t, r, collected.ctx)
	collectionDeleted(t, r, collectionTopic(t, collected.ctx, collectedTopic), "72h")
	if h := r.writer.Head(failed.sid, failed.ctx); h.Marker || h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Collect != nil {
		t.Fatalf("the pass that could not read %s's keys left its head %+v, want its retirement with no collection record", failed.ctx, h)
	}
	collectionPresent(t, r, collectionTopic(t, failed.ctx, failedTopic))
	cut.Store(false)
	before := reads.Load()
	if err := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{Refresh: 96 * time.Hour, Delete: 96 * time.Hour}).Pass(testnats.Context(t)); err != nil {
		t.Fatalf("the next pass answered %v", err)
	}
	if reads.Load() == before {
		t.Fatalf("the next pass, whose scan meets no key by its age, did not read %s's keys, which the pass before could not read", failed.ctx)
	}
	if err := collector.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("the pass after the next answered %v", err)
	}
	headMarked(t, r, failed.ctx)
	collectionDeleted(t, r, collectionTopic(t, failed.ctx, failedTopic), "72h")
}
