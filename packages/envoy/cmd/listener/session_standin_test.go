package main

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// A stand-in accepts only connection closure and context cancellation after explicit shutdown.
// Every live error, and deadline or unrelated errors after shutdown, still fail the test.
func TestAStandInCountsOnlyItsOwnCloseAsTheEndOfAnAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		closed bool
		err    error
		want   bool
	}{
		{"closed: its connection closed", true, natsgo.ErrConnectionClosed, true},
		{"closed: its flushes cancelled", true, context.Canceled, true},
		{"closed: its flushes' deadline passed", true, context.DeadlineExceeded, false},
		{"closed: the server did not answer", true, natsgo.ErrTimeout, false},
		{"live: its connection closed", false, natsgo.ErrConnectionClosed, false},
		{"live: its flushes cancelled", false, context.Canceled, false},
	} {
		standIn := &sessionStandIn{}
		standIn.closed.Store(row.closed)
		if got := standIn.closedUnder(row.err); got != row.want {
			t.Errorf("%s: closedUnder(%v) = %t, want %t", row.name, row.err, got, row.want)
		}
	}
}
