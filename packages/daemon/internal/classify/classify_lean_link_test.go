//go:build leanlink && cgo

package classify

// The leanlink build links the Lean copy of the fold into the test binary (package lean of
// lean/link.go, built by `lake build` in lean/), and every comparison of classify_lean_test.go
// runs against it in this process rather than against a program over a pipe. The default build
// compiles neither this file nor any cgo. The link needs cgo, so a leanlink build with cgo off (a
// vet for another platform, where Go turns cgo off) compiles neither, and its comparisons talk to
// CLASSIFY_MODEL's program or skip, as the default build's do.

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
	pr := h.start
	for _, f := range h.facts {
		if f.kind == "store" {
			continue
		}
		calls = append(calls, factCall(toWPR(pr), f, []string{"h1"}, []wTime{toWTime(pr.HeadUpdatedAt)}))
		pr, _, _ = goFact(t, pr, f)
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
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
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
