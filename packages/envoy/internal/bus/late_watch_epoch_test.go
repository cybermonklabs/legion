package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// The base commit's stand-ins for late_watch_test.go's helpers that read what only the loss
// epoch's code has. This file exists only in the base commit the rows are run against to show
// them failing there; the rows' own commit holds the real helpers. The code before the loss epoch
// has no followedConnLife, no loss epoch and no terminal worker, so: whether something follows a
// connection is read through followedLife, which answers nil exactly when nothing does; there is
// no epoch to read, so the row's check of it reads nothing; and the terminal worker's seam reads as
// reached at once and its release does nothing, so the row's check that the worker reached it,
// which it makes only after its call's answer, reads nothing either: the row fails at the answer.

// lateFollowed reports whether something follows conn (followedLife).
func lateFollowed(conn *nats.Conn) bool {
	return followedLife(conn) != nil
}

// lateEpochOf is nil: the code before the loss epoch has none.
func lateEpochOf(t *testing.T, _ *nats.Conn) <-chan struct{} {
	t.Helper()
	return nil
}

// lateHoldTerminalWorker is a gate already reached, whose opening does nothing: the code before
// the loss epoch runs no terminal worker.
func lateHoldTerminalWorker(t *testing.T, _ *Client) *lateGate {
	t.Helper()
	gate := newLateGate()
	gate.enter.Do(func() { close(gate.entered) })
	return gate
}
