//go:build leanlink && cgo

package proxyrules

// The leanlink build links the Lean copy of this package into the test binary (package lean of
// lean/link.go, built by `lake build` in lean/), and every comparison of airlock_fuzz_test.go and
// airlock_profiles_fuzz_test.go runs against it in this process rather than against a program
// over a pipe. The default build compiles neither this file nor any cgo. The link needs cgo, so
// a leanlink build with cgo off (a vet for another platform, where Go turns cgo off) compiles
// neither, and its comparisons talk to AIRLOCK_MODEL's program or skip, as the default build's do.

import (
	"bytes"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	airlocklean "github.com/sjawhar/envoy/internal/cipher/proxyrules/lean"
	"github.com/sjawhar/envoy/internal/leanwire"
)

func init() { airlockCopy.Link(airlocklean.Serve) }

// TestTheLinkedCopyServesEveryThreadAndKeepsGoSignals calls the copy from many goroutines, each
// locked to an OS thread of its own that ends with it, so each call runs on a thread the Lean
// runtime has not seen before, and holds every answer to the one the first call gave. Then it
// shows that a nil dereference in Go still panics: the copy's initializer replaces the handlers
// of SIGSEGV, SIGBUS and SIGPIPE, which link.go puts back.
func TestTheLinkedCopyServesEveryThreadAndKeepsGoSignals(t *testing.T) {
	c := genCase([]byte("thread"))
	compare(t, c)
	line, err := leanwire.Line(caseProbes(c))
	if err != nil {
		t.Fatal(err)
	}
	want := airlocklean.Serve(line)
	var differed atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			for range 20 {
				if !bytes.Equal(airlocklean.Serve(line), want) {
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
	var k *Kind
	_ = k.Name
}
