package cistore

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's store writes a head's verify request after the read of Dispatch's watch of the
// verify requests (VerifyWatch) made its consumer and before the read began. The watch is of the
// verify keys alone (kvwatch.WithKeys(verifyRequestKeys)), so its consumer is filtered to them. The
// bucket then holds the request, and nothing writes it into the watch's copy (verifyCache), which
// makes no write of its own. The read's scan does not deliver the request, since nothing was
// pending when its consumer was made, and every delivery after the scan's end is held. A read that
// completes at its scan's end leaves the copy without the request, so a listing (Writer.
// VerifyRequests), which answers once the copy follows its bucket, leaves it out and the reconcile
// reads no head for it. A read that waits for its own consumer to pass a barrier completes only
// once the consumer has delivered past the barrier, and the listing names the request.
//
// The read's barrier is a delete marker on bus.BarrierKey, which no verify key matches, so the
// filtered consumer never delivers it: a read that waits for a delivery at or past its barrier
// waits out its bound and logs, at WARN, that it could not read its bucket past it. The watcher
// logs through a recorder of the row's own (kvwatch.WithLogger, after the watch's own options), so
// that line is a fact the row reads, and the row fails naming it rather than waiting for a
// completion that does not come. Every wait ends on its fact, bounded by the test binary's
// deadline alone (testwait).
func TestAVerifyRequestStoredAsTheReadStartsIsListedOnceTheReadCompletes(t *testing.T) {
	head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "85", SHA: "abc0000000000000000000000000000000008445"}
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	s := openStore(t, conn)
	t.Cleanup(s.StopWatch)
	records := &logtest.Recorder{}
	requests := NewVerifyWatch(logging.New("dispatch"), kvwatch.WithLogger(slog.New(records)))
	ended := testwait.Context(t)
	t.Cleanup(func() { requests.End(ended) })

	kv := s.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	handle := bus.NewKeyValue(kv.Legacy(), window, kv.Streams())
	watcher, err := requests.watcherOn(handle)
	if err != nil {
		t.Fatalf("make the watch of the verify requests: %v", err)
	}
	t.Cleanup(window.LetThrough)

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	revision, err := s.requestVerify(t.Context(), head, 1)
	if err != nil {
		t.Fatalf("write the head's verify request through the listener's store: %v", err)
	}
	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	requests.mu.Lock()
	_, held := requests.requests.Get(key)
	requests.mu.Unlock()
	if held {
		t.Fatal("the watch's copy holds the verify request before its read began: the order this row forces did not hold")
	}
	lastSeq := func() uint64 {
		state, err := kv.ReadStreamState(t.Context())
		if err != nil {
			t.Fatalf("read the CI bucket's stream: %v", err)
		}
		return state.LastSeq
	}
	// unsettled fails the row once the watcher has logged that a read could not read its bucket
	// past its barrier: that read removes nothing and is read again, and no wait here ends on it.
	unsettled := func() {
		t.Helper()
		for _, record := range records.Records() {
			if record.Level != slog.LevelWarn || !strings.Contains(record.Message, "could not read its bucket past a barrier") {
				continue
			}
			var cause string
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "error" {
					cause = attr.Value.String()
				}
				return true
			})
			t.Fatalf("the watch's read did not complete: its watcher logged %q (%s), so a listing does not answer and the request stays unlisted", record.Message, cause)
		}
	}
	requested := lastSeq()
	window.Release()

	// The read either follows its bucket at its scan's end, or stores its barrier after the
	// request and waits for its consumer to deliver past it.
	testwait.Eventually(t, "the read to follow its bucket or store its barrier", func() bool {
		unsettled()
		return watcher.Following() || lastSeq() > requested
	})
	if !watcher.Following() {
		window.LetThrough()
		testwait.Eventually(t, "the read to complete past its barrier", func() bool {
			unsettled()
			return watcher.Following()
		})
	}
	listed, err := requests.list(testwait.Context(t), handle)
	if err != nil {
		t.Fatalf("list the verify requests once the read completed: %v", err)
	}
	for _, request := range listed {
		if request.Head == head && request.Revision == revision {
			return
		}
	}
	t.Fatalf("the watch lists %+v once its read completed, want the request of %s at revision %d: the reconcile reads no head for it", listed, key, revision)
}
