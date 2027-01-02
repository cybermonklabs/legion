package substrate

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Answered says whether a call's error is Agent Substrate's answer, such as a refusal, and not a call that got no
// definitive answer: the connection broke (UNAVAILABLE), the call's deadline passed (DEADLINE_EXCEEDED) or it was
// canceled (CANCELED) before an answer came, or the server answered ABORTED, which it does while a first call still
// holds the actor's lease, for example a first suspend (see Client). An owner sends such a call again, the same call
// with the same UID or request ID, until it gets an answer. An error that the client makes itself, before it sends
// the request, is an answer.
func Answered(err error) bool {
	if err == nil {
		return true
	}
	s, ok := status.FromError(err)
	if !ok {
		return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
	}
	switch s.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Aborted:
		return false
	}
	return true
}
