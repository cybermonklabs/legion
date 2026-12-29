package cistore

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	t.Parallel()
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
	kvwatchtest.FinishHeldRead(t, window, waits, watcher)
	listed, err := requests.list(testwait.Context(t), handle)
	named := func(request contracts.CIVerifyRequest) bool {
		return request.Head == head && request.Revision == revision
	}
	if !slices.ContainsFunc(listed, named) {
		t.Fatalf("the watch lists %+v once its read completed, want the request of %s at revision %d: the reconcile reads no head for it; the listing's error: %v", listed, key, revision, err)
	}
	if !waits.Waiting() {
		t.Fatal("the watch's read completed at its scan's end without waiting for its newest record: its scan delivered the request, so the order this row forces did not hold")
	}
}
