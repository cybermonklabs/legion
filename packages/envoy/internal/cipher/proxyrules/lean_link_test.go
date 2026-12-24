//go:build leanlink && cgo

package proxyrules

import (
	"bytes"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/modelbytes"
	airlocklean "github.com/sjawhar/envoy/internal/cipher/proxyrules/lean"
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
	line, err := modelbytes.Line(caseProbes(c))
	if err != nil {
		t.Fatal(err)
	}
	want := airlocklean.Serve(line)
	var differed atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			runtime.LockOSThread()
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
