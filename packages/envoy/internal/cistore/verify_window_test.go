package cistore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's store writes a head's verify request after the read of Dispatch's watch of the
// verify requests (VerifyWatch) made its consumer and before the read began. The watch is of the
// verify keys alone (kvwatch.WithKeys(verifyRequestKeys)). The bucket then holds the request, and
// nothing writes it into the watch's copy (verifyCache), which makes no write of its own. The
// read's scan does not deliver the request, since nothing was pending when its consumer was made,
// and every delivery after the scan's end is held. A read that completes at its scan's end leaves
// the copy without the request, so a listing (Writer.VerifyRequests), which answers once the copy
// follows its bucket, leaves it out and the reconcile reads no head for it. A read that waits,
// once its scan has ended, for its consumer to deliver the newest record of the verify keys its
// bucket held then (kvwatch's completeRead) completes only once the consumer has delivered the
// request, and the listing names the request. Every wait ends on its fact, bounded by the test
// binary's deadline alone (testwait).
func TestAVerifyRequestStoredAsTheReadStartsIsListedOnceTheReadCompletes(t *testing.T) {
	head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "85", SHA: "abc0000000000000000000000000000000008445"}
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	s := openStore(t, conn)
	t.Cleanup(s.StopWatch)
	waits := &kvwatchtest.ReadWait{}
	requests := NewVerifyWatch(logging.New("dispatch"), waits.Option())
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
	revision, err := s.requestVerify(t.Context(), head, 1, id.New())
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
	window.Release()

	// The read either follows its bucket at its scan's end, or waits past it for its consumer to
	// deliver the request.
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := watcher.Following() || waits.Waiting()
		return ended, ended
	})
	if !watcher.Following() {
		window.LetThrough()
	}
	kvwatchtest.AwaitFollowing(t, "the read to complete", watcher)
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
