package catchup

import (
	"context"
	"errors"
	"testing"
	"time"
)

type passedDeadline struct{ context.Context }

func (passedDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// A renewal due after T_a, while the deadline's timer has not yet cancelled the attempt's context,
// sends nothing and ends the attempt as T_a does, so the attempt's delete goes out on the revision
// of its last landed renewal.
func TestARenewalDueAfterTaSendsNothing(t *testing.T) {
	t.Parallel()
	sends := 0
	s := &Service{hooks: hooks{conditionalWrite: func(context.Context, writeKind, string, uint64) error {
		sends++
		return errors.New("the renewal reached its send")
	}}}
	held := &heldContext{subject: "$KV.envoy_context_records.ckey.hold", revision: 7}
	var ended error
	err := s.renewContextHold(passedDeadline{t.Context()}, nil, held, func(cause error) { ended = cause })
	if sends != 0 {
		t.Errorf("a renewal due after T_a reached its send %d times, want none", sends)
	}
	if err != context.DeadlineExceeded || ended != context.DeadlineExceeded {
		t.Errorf("a renewal due after T_a answered %v and ended its attempt with %v, want context.DeadlineExceeded for both", err, ended)
	}
}
