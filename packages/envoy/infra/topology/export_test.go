package topology

import (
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
