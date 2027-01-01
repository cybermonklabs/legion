package substrate

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Answered says whether a call's error is Agent Substrate's answer, such as a refusal, and not a call that got no
// response: the connection broke, the call's deadline passed or it was canceled before an answer came. An owner
// sends a call that got no response again until it gets one. An error that the client makes itself, before it
// sends the request, is an answer.
func Answered(err error) bool {
	if err == nil {
		return true
	}
	s, ok := status.FromError(err)
	if !ok {
		return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
	}
	switch s.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return false
	}
	return true
}
