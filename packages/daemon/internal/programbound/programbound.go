// Package programbound is where a wait of legion's on something outside it, a program it starts or
// a service it calls, takes its bound. Each bound is a variable its package registers beside its
// declaration with the value the product means (Register), and each wait asks for it when it
// starts (Of).
//
// In a legion binary that is all: Of answers the variable. A test binary of this module that runs
// these waits on stand-ins gives them its own deadline instead (SetDeadline), because each product
// bound is sized for the real program, and on a loaded machine a stand-in, or a git behind a
// script, can take longer to start and answer than the real program's bound allows: at a box load
// of about 1,100 a git behind a one-line script ran past `legion gh`'s 30 s for its configuration
// read, and the row read the kill as a refusal. A program that never answers still fails its row by
// name, at the deadline less a margin. The standalone CLI and pre-push test fixtures
// read their deadlines from files that only their test builds know how to read.
package programbound

import (
	"sync"
	"testing"
	"time"
)

// Margin is how long before the test binary's deadline a bound given that deadline runs out: the
// time a row whose program never answered has to fail by name, and its cleanups to run, before go
// test's alarm panics the binary. It is testwait.Receive's.
const Margin = 30 * time.Second

var (
	mu sync.RWMutex
	// registered is each registered bound and the value it held when it was registered.
	registered = map[*time.Duration]time.Duration{}
	// deadline is the test binary's deadline, zero in a legion binary.
	deadline time.Time
)

// Register records each of bounds, with the value it holds now as the product's own. A package
// registers its bounds in an init, before any test can set one.
func Register(bounds ...*time.Duration) {
	mu.Lock()
	defer mu.Unlock()
	for _, bound := range bounds {
		registered[bound] = *bound
	}
}

// Of is the bound a wait that starts now takes: *bound, unless a test binary's deadline is set
// and *bound is registered and still holds its registered value, when it is what is left of that
// deadline less Margin. A bound a test has set to a value of its own, to read its stop, keeps that
// value.
func Of(bound *time.Duration) time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	if product, ok := registered[bound]; !ok || deadline.IsZero() || *bound != product {
		return *bound
	}
	return time.Until(deadline) - Margin
}

// SetDeadline gives every registered bound no test has set the deadline end (Of), and the zero
// time takes it away. Only a test binary calls it: from its TestMain, before any test runs, or
// from a serial test, which sets back what it found before the parallel tests run. Anywhere else
// it panics, so no production caller can stretch every bound (testing.Testing).
func SetDeadline(end time.Time) {
	if !testing.Testing() {
		panic("programbound: SetDeadline outside a test binary")
	}
	setDeadline(end)
}

func setDeadline(end time.Time) {
	mu.Lock()
	defer mu.Unlock()
	deadline = end
}
