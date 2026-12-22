// Package programbound is where a wait of legion's on something outside it, a program it starts or
// a service it calls, takes its bound. Each bound is a variable its package registers beside its
// declaration with the value the product means (Register), and each wait asks for it when it
// starts (Of).
//
// In a legion binary that is all: Of answers the variable. A test binary of this module that runs
// these waits on stand-ins gives them its own deadline and a span instead (SetDeadline), because
// each product bound is sized for the real program, and on a loaded machine a stand-in, or a git
// behind a script, can take longer to start and answer than the real program's bound allows: at a
// box load of about 1,100 a git behind a one-line script ran past `legion gh`'s 30 s for its
// configuration read, and the row read the kill as a refusal. A program that never answers still
// fails its row by name, at the end of the span from the moment its wait starts, or at the deadline
// less a margin where that comes first. A binary such a test builds and runs carries the deadline
// and the span in at link time (linkedDeadline, linkedSpan), which no environment or flag of a
// released binary can set.
package programbound

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Margin is how long before the test binary's deadline a bound given that deadline runs out: the
// time a row whose program never answered has to fail by name, and its cleanups to run, before go
// test's alarm panics the binary. It is testwait.Receive's.
const Margin = 30 * time.Second

// linkedDeadline is the deadline of the test binary that built this binary, in RFC 3339 with
// nanoseconds, and linkedSpan the span of each wait under it, a time.ParseDuration text, linked in
// together by the tests that build `legion` alone (`-ldflags "-X
// github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadline=<t> -X
// github.com/sjawhar/legion/daemon/internal/programbound.linkedSpan=<d>"`): cmd/legion's
// (legionLinkFlags); both empty in every other build, release and image builds included.
var linkedDeadline, linkedSpan string

var (
	mu sync.RWMutex
	// registered is each registered bound and the value it held when it was registered.
	registered = map[*time.Duration]time.Duration{}
	// deadline is the test binary's deadline, zero in a legion binary.
	deadline time.Time
	// span is how long each wait that starts under deadline takes at most, positive wherever
	// deadline is set.
	span time.Duration
)

// init reads linkedDeadline and linkedSpan. A deadline that is set and does not parse, a deadline
// linked with no span or a span that is no positive duration, or a span linked with no deadline, is
// a broken link of the tests' build, which would quietly give the built binary bounds other than
// the ones its test meant, so it panics.
func init() {
	if linkedDeadline == "" {
		if linkedSpan != "" {
			panic(fmt.Sprintf("programbound: linkedSpan %q is linked with no linkedDeadline", linkedSpan))
		}
		return
	}
	linked, err := time.Parse(time.RFC3339Nano, linkedDeadline)
	if err != nil {
		panic(fmt.Sprintf("programbound: linkedDeadline %q is no RFC 3339 time: %v", linkedDeadline, err))
	}
	linkedFor, err := time.ParseDuration(linkedSpan)
	if err != nil || linkedFor <= 0 {
		panic(fmt.Sprintf("programbound: linkedSpan %q beside linkedDeadline %q is no positive duration", linkedSpan, linkedDeadline))
	}
	deadline, span = linked, linkedFor
}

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
// and *bound is registered and still holds its registered value, when it is the span, or what is
// left of that deadline less Margin where that is shorter. A bound a test has set to a value of its
// own, to read its stop, keeps that value.
func Of(bound *time.Duration) time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	if product, ok := registered[bound]; !ok || deadline.IsZero() || *bound != product {
		return *bound
	}
	return min(time.Until(deadline)-Margin, span)
}

// SetDeadline gives every registered bound no test has set the deadline end and the span within
// (Of), and the zero time takes them away. A non-zero end with a span of zero or less panics. Only
// a test binary calls it: from its TestMain, before any test runs, or from a serial test, which
// sets back what it found before the parallel tests run. Anywhere else it panics, so no production
// caller can stretch every bound (testing.Testing).
func SetDeadline(end time.Time, within time.Duration) {
	if !testing.Testing() {
		panic("programbound: SetDeadline outside a test binary")
	}
	setDeadline(end, within)
}

// setDeadline is SetDeadline's work, which the pre-push fixture build reaches too
// (SetPrepushFixtureDeadline). A non-zero end with a span of zero or less panics.
func setDeadline(end time.Time, within time.Duration) {
	if !end.IsZero() && within <= 0 {
		panic(fmt.Sprintf("programbound: a deadline of %s is given no positive span (%s)", end.Format(time.RFC3339Nano), within))
	}
	mu.Lock()
	defer mu.Unlock()
	deadline, span = end, within
}
