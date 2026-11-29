//go:build leanclassify

package classify

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestMain prints how many calls reached the Lean implementation when LEAN_CLASSIFY_COUNT is set,
// so a run of one test says whether that test exercised the Lean code at all.
func TestMain(m *testing.M) {
	code := m.Run()
	if os.Getenv("LEAN_CLASSIFY_COUNT") != "" {
		fmt.Printf("lean-calls=%d\n", leanCalls.Load())
	}
	os.Exit(code)
}

// The Lean runtime serves calls from any OS thread, including threads Go starts and ends while
// the test runs, and Go's own SIGSEGV handler still turns a nil dereference into a panic after the
// Lean initializer ran.
func TestLeanRuntimeServesEveryThreadAndKeepsGoSignals(t *testing.T) {
	t.Logf("signal handlers the Lean initializer replaced (bit 0 SIGSEGV, 1 SIGBUS, 2 SIGPIPE): %03b", leanSignalsReplaced())
	pr := record.PullRequest{HeadSHA: "h1", CheckedHead: "h1"}
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
			for range 50 {
				if !Settled(pr) || Settled(record.PullRequest{HeadSHA: "h2", CheckedHead: "h1"}) {
					t.Error("Settled answered wrongly on a fresh thread")
					return
				}
			}
		}()
	}
	wg.Wait()
	defer func() {
		if recover() == nil {
			t.Fatal("no panic from a nil dereference")
		}
	}()
	var p *int
	_ = *p
}
