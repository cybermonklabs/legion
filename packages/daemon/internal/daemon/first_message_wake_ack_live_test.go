//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// firstMessageLastWake is the stream sequence of the newest role wake report of token's role the
// listener stored, marked kept as kept says (decodeWakeReport), and 0 for none.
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

// firstMessageAwaitWakeAck waits until the listener has stored a role wake report of token's role
// later than after, marked kept as kept says, and the daemon's wake consumer has acknowledged it
// (wakeAcked), so the test judges whether the daemon made a claim of that report. It answers the
// report's stream sequence.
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
