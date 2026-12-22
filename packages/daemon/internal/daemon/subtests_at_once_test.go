package daemon

import (
	"sync"
	"testing"
)

// subtestsAtOnce returns run, which starts f as a subtest of t called name on a goroutine of its
// own, and wait, which returns once every subtest that run started has ended (testing.T.Run may be
// called from several goroutines at once).
//
// Its callers' cases each wait on their own part of one rig far longer than they compute: on its
// daemon's ticks and outbox sweeps, its launchers, its listener and Postgres answers. So they wait at
// once within the one parallel slot (-test.parallel) their test holds. As parallel subtests they
// would queue for slots behind every test of the binary still waiting for one, and in a group whose
// slots are all taken that wait costs what running them at once saves: the nine cases of
// TestAWaitingProductionCheckerReceivesMessagesAndReleasesItsPod as parallel subtests waited 92 s
// for slots in daemon_group5_test's tests and ended no sooner than in turn.
//
// Cases that each start a daemon and a scratch Dispatch of their own compute as much as they wait,
// and at once they slow the whole binary on a 4-CPU runner: eleven launch-profile walks took
// daemon_group4_test from 302 to 379 s on a 4-CPU build pod, and 45 lanes of the two-status-request
// matrix took daemon_group3_test from 337 to 487 s.
func subtestsAtOnce(t *testing.T) (run func(name string, f func(t *testing.T)), wait func()) {
	var running sync.WaitGroup
	return func(name string, f func(t *testing.T)) {
		running.Go(func() { t.Run(name, f) })
	}, running.Wait
}
