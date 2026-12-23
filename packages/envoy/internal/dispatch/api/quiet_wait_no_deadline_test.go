//go:build testhooks

package api

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Under go test -timeout 0 the test binary has no deadline, so neither has the quiet wait
// (awaitQuietDatabase, testwait.Until): it ends only once a read of it finds nothing busy. An xid
// fixture arms its spec's settlement xidFixtureSettlesNothing out, a settlement that runs beside
// no measurement, so a read of the wait over a built fixture with no deadline finds nothing busy,
// as a read under a deadline does. A read that counts that armed settlement as work holds every
// test that builds an xid fixture - the seeding's own wait first (seedXidTemplate) - for the whole
// of that delay under -timeout 0, where the same test passed at the merge base in seconds.
// The read runs through testwait.Returns, so a writer that holds it gives up with the test's other
// waits; its own context keeps no deadline, as the wait's has none under -timeout 0. It runs off
// the test goroutine, so a failure of its own stops it through stoppingTB, which the test reports.
func TestAQuietReadWithNoDeadlineFindsABuiltXidFixtureIdle(t *testing.T) {
	t.Parallel()
	f := newXidFixture(t, testServerOptions{}, "")
	name := f.database.Pool.Config().ConnConfig.Database
	stopping := &stoppingTB{TB: t}
	var busy string
	testwait.Returns(t, "one read of the quiet wait with no deadline", func() {
		busy = quietBusy(stopping, context.Background(), f.database, name, false)
	})
	if stop := stopping.stop(); stop != "" {
		t.Fatalf("the read of the quiet wait stopped: %s", stop)
	}
	if busy != "" {
		t.Fatalf("a read of the quiet wait with no deadline (go test -timeout 0) over a built xid fixture found %q busy, want nothing: the wait over every xid fixture would last its settle delay, %s", busy, xidFixtureSettlesNothing)
	}
}

// stoppingTB is a testing.TB whose Fatal, Fatalf and FailNow record why and stop the goroutine that
// calls them (runtime.Goexit), as a test's own do, without failing the test it wraps.
type stoppingTB struct {
	testing.TB
	mu      sync.Mutex
	stopped string
}

func (s *stoppingTB) Fatalf(format string, args ...any) {
	s.mu.Lock()
	s.stopped = fmt.Sprintf(format, args...)
	s.mu.Unlock()
	runtime.Goexit()
}

func (s *stoppingTB) Fatal(args ...any) { s.Fatalf("%s", fmt.Sprint(args...)) }

func (s *stoppingTB) FailNow() { s.Fatalf("FailNow") }

// stop is why the TB was stopped, empty when it was not.
func (s *stoppingTB) stop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}
