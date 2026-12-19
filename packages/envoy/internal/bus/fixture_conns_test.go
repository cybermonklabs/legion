package bus

import (
	"runtime"
	"testing"
	"weak"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A connection a test fixture marked as its own (CreateCopiedBucketsOn) is held weakly: once
// nothing else references it, it is collected and its mark removed, so a test process keeps no
// fixture connection, and nothing it references, after its test is done with it. A connection still
// referenced stays marked.
func TestAFixtureConnectionIsForgottenOnceCollected(t *testing.T) {
	// Not parallel: it runs the whole process's garbage collector (runtime.GC) at each look of
	// its wait until the dropped connection's mark disappears.
	kept := &nats.Conn{}
	CreateCopiedBucketsOn(kept)
	dropped := &nats.Conn{}
	CreateCopiedBucketsOn(dropped)
	keptKey, droppedKey := weak.Make(kept), weak.Make(dropped)
	if _, ok := fixtureConns.Load(droppedKey); !ok {
		t.Fatal("control: the mark of the connection about to be dropped was not recorded")
	}
	dropped = nil
	testwait.Until(t, "the mark of a fixture connection nothing references to go once it is collected (the last read is whether it was still marked)", func() (bool, bool) {
		runtime.GC()
		_, marked := fixtureConns.Load(droppedKey)
		return marked, !marked
	})
	if _, ok := fixtureConns.Load(keptKey); !ok {
		t.Fatal("a fixture connection the test still references lost its mark")
	}
	runtime.KeepAlive(kept)
}
