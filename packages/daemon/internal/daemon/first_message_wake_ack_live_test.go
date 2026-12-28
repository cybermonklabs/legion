//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func firstMessageLastWake(r *rig, token claim.Token, kept bool) uint64 {
	var latest uint64
	for _, message := range r.nats.storedOn("notifications.legion.wake") {
		report, ok := decodeWakeReport(message.data)
		if ok && report.Kind == "role_message" && report.Role == string(token) && report.Kept == kept && message.seq > latest {
			latest = message.seq
		}
	}
	return latest
}

func firstMessageAwaitWakeAck(t *testing.T, r *rig, token claim.Token, kept bool, after uint64) uint64 {
	t.Helper()
	what := "the kept wake report of " + string(token)
	if !kept {
		what = "the unkept wake report of " + string(token)
	}
	var sequence uint64
	r.await(what, 3*time.Minute, func() bool {
		sequence = firstMessageLastWake(r, token, kept)
		return sequence > after
	})
	r.await("the daemon to acknowledge "+what, 3*time.Minute, func() bool {
		return wakeAcked(testwait.Context(t), r.nats.js, r.cfg.Project, sequence)
	})
	return sequence
}

func legionPlanted121() {
	x := 121
	x = x // planted 121
	_ = x
}
