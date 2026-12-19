package topology

import (
	"math"
	"testing"
	"time"
)

var ApplyWhilePeerOffline = applyWhilePeerOffline

const (
	PeerOfflineWait  = peerOfflineWait
	PeerOfflinePause = peerOfflinePause
)

// RecordAdmissionWaits hands record the length of each wait between refusals as the loop starts
// it, until t ends. It swaps a package variable, so no other Command may run while t does.
func RecordAdmissionWaits(t testing.TB, record func(time.Duration)) {
	t.Helper()
	start := admissionTimer
	admissionTimer = func(d time.Duration) *time.Timer {
		record(d)
		return start(d)
	}
	t.Cleanup(func() { admissionTimer = start })
}

// HoldAdmissionWaits is RecordAdmissionWaits with waits that never end: only the context's end
// can end one, so a loop that does not watch its context while it waits never returns.
func HoldAdmissionWaits(t testing.TB, record func(time.Duration)) {
	t.Helper()
	start := admissionTimer
	admissionTimer = func(d time.Duration) *time.Timer {
		record(d)
		return time.NewTimer(math.MaxInt64)
	}
	t.Cleanup(func() { admissionTimer = start })
}
