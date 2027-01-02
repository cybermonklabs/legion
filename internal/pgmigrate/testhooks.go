//go:build testhooks

package pgmigrate

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type lockingHooks struct {
	watchOptions []watchOption
}

func (h lockingHooks) runBeforeStartWatch(opts *[]watchOption) {
	*opts = append(*opts, h.watchOptions...)
}

type watchHooks struct {
	stopDecided func()
}

func (watchHooks) runBeforeWatch(cuts bool, deadline clock.Deadline, cuttingBound func() time.Duration) {
	if zeroDeadlineCutsPanic && cuts && deadline.IsZero() && cuttingBound == nil {
		panic(zeroDeadlineCut)
	}
}

func (h watchHooks) runWhenStopDecided() {
	if h.stopDecided != nil {
		h.stopDecided()
	}
}

func (watchHooks) runBeforeDefaultDeadline() {
	if guardCalled {
		panic(guardAndDefault)
	}
	defaultCalled = true
}

const zeroDeadlineCut = "pgmigrate: a lock watch armed to cut has a zero Deadline and no stated reason, so each cutting reading would end at production's deadlineCancelTimeout: give the test's Locking (a store's through its SetLockingDeadlineForTest), or its startWatch, the test's give-up, the end testwait.GiveUpAt(t) reports, or, in pgmigrate's own tests, state the reason for another bound with withCuttingBound"

const guardAndDefault = "pgmigrate: PanicOnZeroDeadlineCutsForTest and DefaultDeadlineForTest exclude each other in one binary, since the default fills every zero Deadline the guard looks for"

var guardCalled, defaultCalled, zeroDeadlineCutsPanic bool

// PanicOnZeroDeadlineCutsForTest takes testwait.MainGiveUpAt's answer. Where the binary has a
// deadline, startWatch then panics at a watch armed to cut with a zero Deadline and no stated
// reason. Where it has none (bounded false, as under -timeout 0), no store has a give-up to take,
// so the guard stays off. A test binary's TestMain calls it before any test runs, so startWatch
// reads the switch without a lock; production never calls it.
func PanicOnZeroDeadlineCutsForTest(_ time.Time, bounded bool) {
	if defaultCalled {
		panic(guardAndDefault)
	}
	guardCalled = true
	zeroDeadlineCutsPanic = bounded
}

type lexHooks struct {
	opCharRead   func()
	opRunScanned func(run opRun, slash, dash int)
}

func (h lexHooks) runAfterOpCharRead() {
	if h.opCharRead != nil {
		h.opCharRead()
	}
}

func (h lexHooks) runAfterOpRunScanned(run opRun, slash, dash int) {
	if h.opRunScanned != nil {
		h.opRunScanned(run, slash, dash)
	}
}
