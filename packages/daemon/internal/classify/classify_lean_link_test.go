//go:build leanlink && cgo

package classify

import (
	"bytes"
	"encoding/json"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	classifylean "github.com/sjawhar/legion/daemon/internal/classify/lean"
)

func init() { classifyCopy.Link(classifylean.Serve) }

// TestTheLinkedCopyServesEveryThreadAndKeepsGoSignals calls the copy from many goroutines, each
// locked to an OS thread of its own that ends with it, so each call runs on a thread the Lean
// runtime has not seen before, and holds every answer to the one the first call gave. Then it
// shows that a nil dereference in Go still panics once the copy has started. The copy's
// initializer leaves a SIGSEGV handler Go installed in place, so this holds the end of what
// link.go guards and not its work: what the initializer does change, SIGPIPE's handler and the
// alternate signal stack of the thread it ran on, init_copy puts back and checks itself.
func TestTheLinkedCopyServesEveryThreadAndKeepsGoSignals(t *testing.T) {
	h := decodeHistory(copySeeds()["settlements"])
	compareHistory(t, h, nil)
	var calls []wFactCall
	var wire clockWire
	pr := h.start
	for _, f := range h.facts {
		if f.kind == "store" {
			continue
		}
		calls = append(calls, wire.factCall(wire.toWPR(pr), f, []string{"h1"}, []wTime{wire.toWTime(pr.HeadUpdatedAt)}))
		pr, _, _ = wire.goFact(t, pr, f)
	}
	line, err := json.Marshal(callLine{Calls: calls})
	if err != nil {
		t.Fatal(err)
	}
	want := classifylean.Serve(line)
	var differed atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			runtime.LockOSThread()
			for range 20 {
				if !bytes.Equal(classifylean.Serve(line), want) {
					differed.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if n := differed.Load(); n != 0 {
		t.Fatalf("%d of 640 calls on fresh threads answered other than the first call", n)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a nil dereference did not panic after the copy started")
		}
	}()
	var p *SettlementCandidate
	_ = p.Head
}
