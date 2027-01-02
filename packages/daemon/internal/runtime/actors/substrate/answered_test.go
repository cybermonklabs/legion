package substrate

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// An owner sends a call again only when it got no definitive answer: a refusal of Agent Substrate is an answer, also
// when the client wraps it, and a broken connection, a passed deadline, a cancel or an ABORTED is not. The server
// answers ABORTED while a first suspend still holds the actor's lease.
//
// Control: an Answered that takes every error for an answer fails the cases of no response, and the Answered of
// before this change, which took ABORTED for an answer, fails the two ABORTED rows.
func TestAnAnswerIsARefusalAndNotACallThatGotNoResponse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err      error
		answered bool
	}{
		"no error":                        {nil, true},
		"a refusal":                       {status.Error(codes.FailedPrecondition, "actor has no live process"), true},
		"a refusal that is wrapped":       {fmt.Errorf("SuspendActor a/b: %w", status.Error(codes.FailedPrecondition, "no")), true},
		"an actor that is gone":           {fmt.Errorf("%w: %w", ErrGone, status.Error(codes.NotFound, "no actor")), true},
		"an error before a request":       {ErrNoUID, true},
		"a reply that was lost":           {fmt.Errorf("SuspendActor a/b: %w", status.Error(codes.Unavailable, "lost")), false},
		"a deadline that passed":          {status.Error(codes.DeadlineExceeded, "deadline"), false},
		"a call that was canceled":        {status.Error(codes.Canceled, "canceled"), false},
		"a context that ended first":      {fmt.Errorf("SuspendActor: %w", context.DeadlineExceeded), false},
		"a context that was ended":        {errors.Join(errors.New("call"), context.Canceled), false},
		"a lease that another call holds": {fmt.Errorf("SuspendActor a/b: %w", status.Error(codes.Aborted, "actor is busy")), false},
		"a UID guard that does not match": {status.Error(codes.Aborted, "Actor a/b does not have uid c"), false},
	} {
		if got := Answered(tc.err); got != tc.answered {
			t.Errorf("%s: Answered(%v) = %t, want %t", name, tc.err, got, tc.answered)
		}
	}
}
