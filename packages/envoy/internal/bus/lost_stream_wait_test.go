package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A read the connection's loss cut off, or one refused while the connection was reconnecting, says
// nothing of how long the server takes to answer, so it leaves its run's read limit as it was
// (limitedRead): neither doubling it as an unanswered read does nor resetting an elevated limit as
// a fast server answer does. Doubled at each lost read, the limit would reach RequestTimeout after
// four of them, and a read the server lost on the new connection would then cost ten seconds rather
// than firstReadLimit; reset on ErrReconnecting, a limit already raised for a slow server would
// drop back to firstReadLimit.
//
// The control row is a read the server left unanswered (nats.ErrTimeout): it doubles the limit, so
// the test reads the change it rules out for connection loss and reconnect refusal.
func TestAReadTheConnectionsLossCutOffLeavesTheReadLimitAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		priorLost bool
		err       error
		want      time.Duration
	}{
		{"a read the loss cut off", false, ErrRequestLostWithConnection, firstReadLimit},
		{"a read the loss cut off after a lost read", true, ErrRequestLostWithConnection, 2 * firstReadLimit},
		{"a read refused while the connection was reconnecting", true, ErrReconnecting, 2 * firstReadLimit},
		{"a read the server left unanswered, the control", false, nats.ErrTimeout, 2 * firstReadLimit},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := startReads(t.Context(), clocktest.New(time.Now()))
			limit := readLimitOf(ctx)
			if row.priorLost {
				limit.lost()
			}
			_, _, answered, err := limitedRead(ctx, limit, func() (*nats.StreamInfo, error) { return nil, row.err })
			if !answered || !errors.Is(err, row.err) {
				t.Fatalf("the read answered %v (answered %t), want %v", err, answered, row.err)
			}
			if limit.limit != row.want {
				t.Fatalf("the read limit after a read that answered %v is %s, want %s", row.err, limit.limit, row.want)
			}
		})
	}
}
