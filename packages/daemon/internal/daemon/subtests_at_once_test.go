package daemon

import (
	"sync"
	"testing"
)

// subtestsAtOnce returns run, which starts f as a subtest of t called name on a goroutine of its
// own, and wait, which returns once every subtest that run started has ended (testing.T.Run may be
// called from several goroutines at once).
//
// Its callers' cases each wait on a rig of their own, or on their own part of one, far longer than
// they compute: on a daemon's ticks and outbox sweeps, launchers, Dispatch and Postgres answers. So
// they wait at once within the one parallel slot (-test.parallel) their test holds. As parallel
// subtests they would queue for slots behind every test of the binary still waiting for one, and in
// a group whose slots are all taken that wait costs what running them at once saves: the nine cases
// of TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod as parallel subtests waited 92 s
// for slots in daemon_group5_test's tests and ended no sooner than in turn.
func subtestsAtOnce(t *testing.T) (run func(name string, f func(t *testing.T)), wait func()) {
	var running sync.WaitGroup
	return func(name string, f func(t *testing.T)) {
		running.Go(func() { t.Run(name, f) })
	}, running.Wait
}
