package testwait

import (
	"testing"
	"time"
)

// A wait bounded only by the test binary's deadline costs the PACKAGE, not the test that waits.
// Its fact never comes, so it holds until the margin before the deadline, fails there by name as
// the margin intends, and Go's alarm then panics the binary with every test still running - the
// ones behind it in the parallel queue above all - so each of those loses its verdict without
// having done anything wrong. Measured: daemon-go-race leg 3, job 140311446907 at f1db1daf, one
// wait of 1,729.51 s, 47 top-level tests and 9 subtests lost, FAIL .../internal/daemon 1800.156s.
// One verdict earned, 56 lost.
//
// The margin alone cannot prevent it, because the margin is a span (30 s) while the budget is the
// -timeout: at CI's 30 minutes a hung wait held 29 min 30 s, 98.3% of the budget, and at the
// 15-minute legs 14 min 30 s, 96.7%.
//
// So a deadline-bound wait takes a SHARE of what is left rather than all of it: Eventually and
// Until (poll, through shared) and Remaining give up at what is left of the deadline less the
// margin, divided by Share. The cost is asymmetric, which is why a fraction needs no perfect
// value: it only has to beat "all of it". A wait that legitimately needs the whole of what is left
// says so by name, WholeRemaining, and TestOnlyANamedWaitTakesAllOfWhatIsLeftOfTheDeadline lists
// each such call with why it needs the whole. Bounded, WithinPolling, Holds and ReceiveWithin take
// the caller's own bound, and Receive and Context run to the deadline less their margin: none of
// them takes a share.
//
// Bounded(t, 1<<60, spare), which names no ceiling of its own, is the whole of what is left
// written out by hand, the 98.3% fault in another spelling; the same census fails on it, so a
// wait that names no ceiling calls Remaining, or WholeRemaining where it must outlast the waits
// beside it.

// Share is how many waits' worth of the remaining budget one deadline-bound wait may take: a wait
// takes a quarter of what is left. Four is chosen from what the budget must cover rather than from
// taste: a test binary runs tests in parallel, so after one wait has hung and given up, what is
// left must still cover the tests queued behind it. A quarter of CI's 30-minute race budget is
// 7 min 30 s for a wait that begins as the binary starts, and it leaves 22 min 30 s for everything
// behind it. The honest waits the rule governs sit far inside it: in the go test event files of
// four daemon-go-race runs where it passed, TestPendingBasisWaitsOnTheAncestorRequest, whose wait
// in settled() is testwait.Holds(testwait.Remaining(t), ...), took 26.04 to 33.94 s as a whole
// test, at most 0.079 of the share it had when it began (427.7 s, job 140393202149). A smaller
// share buys more room for the rest and risks an honest wait; a larger one approaches "all of it".
const Share = 4

// shareOf is the span a wait beginning with left of the budget may take: left/Share.
func shareOf(left time.Duration) time.Duration {
	return left / Share
}

// shared is the moment a deadline-bound wait in t that begins at start gives up: start plus a
// share of what is left then of the deadline less the margin (giveUpAt), and false when the binary
// has no deadline (-timeout 0). It is never later than giveUpAt's moment, so a wait still leaves
// its test the margin to fail in and run its cleanups; a wait that begins with that moment passed
// ends at it. The caller reads start once and passes it, so the share and the caller's own reading
// of whether the wait began spent come from one reading of the clock.
func shared(t testing.TB, start time.Time) (time.Time, bool) {
	end, bounded := giveUpAt(t)
	if !bounded {
		return time.Time{}, false
	}
	left := end.Sub(start)
	if left <= 0 {
		return end, true
	}
	return start.Add(shareOf(left)), true
}
