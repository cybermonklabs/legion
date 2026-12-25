package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// requestTimeoutRow marks the context of a row's own requests, so the row reads the ends of those
// alone among the client's.
type requestTimeoutRow struct{}

// requestEnd is one request's end as WithRequestTimeout's function was told it, with the name its
// context carried.
type requestEnd struct {
	took     time.Duration
	timedOut bool
	name     TimedRequest
}

// A client given WithRequestTimeout bounds each request by that timeout under a caller's deadline
// far beyond it, a read of a stream's state, a stream message get and a confirmed request alike,
// and tells the option's function of each request's end under a context that names the request
// where it has a name: a request the server answers ends with no timeout, and one whose answer the
// server holds ends at the timeout, as context.DeadlineExceeded.
func TestARequestTimeoutBoundsEachRequestUnderALaterDeadlineAndReportsItsEnd(t *testing.T) {
	t.Parallel()
	const timeout = 200 * time.Millisecond
	ends := make(chan requestEnd, 16)
	client, server := ownServerClient(t, WithRequestTimeout(timeout, func(ctx context.Context, took time.Duration, timedOut bool) {
		if ctx.Value(requestTimeoutRow{}) != nil {
			name, _ := TimedRequestOf(ctx)
			ends <- requestEnd{took: took, timedOut: timedOut, name: name}
		}
	}))
	ctx := context.WithValue(testwait.Context(t), requestTimeoutRow{}, true)
	requests := map[string]struct {
		send func() error
		name TimedRequest
	}{
		"a read of a stream's state": {func() error {
			_, err := client.StreamStatus(ctx, "REQUEST_TIMEOUT_ROW", "")
			return err
		}, TimedRequest{Op: TimedInfo, Subject: "REQUEST_TIMEOUT_ROW"}},
		"a stream message get": {func() error {
			_, err := client.LastBySubject(ctx, "REQUEST_TIMEOUT_ROW", "request.timeout.row")
			return err
		}, TimedRequest{Op: TimedRead, Subject: "request.timeout.row"}},
		"a confirmed request": {func() error {
			_, err := client.APIRequester().RequestWithContext(ctx, "$JS.API.INFO", nil)
			return err
		}, TimedRequest{}},
	}
	for what, request := range requests {
		_ = request.send()
		end := testwait.Receive(t, "the end of "+what+" the server answers", ends)
		if end.timedOut {
			t.Errorf("%s the server answered was told as ended at the timeout after %s", what, end.took)
		}
		if end.name != request.name {
			t.Errorf("%s the server answered was told as %+v, want %+v", what, end.name, request.name)
		}
	}
	thaw := server.FreezeReplies(t)
	t.Cleanup(thaw)
	for what, request := range requests {
		held := runCall(func() (struct{}, error) { return struct{}{}, request.send() })
		_, err := held.await(t, what+" whose answer the server holds to end")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s whose answer the server holds ended with %v, want context.DeadlineExceeded", what, err)
		}
		end := testwait.Receive(t, "the end of "+what+" whose answer the server holds", ends)
		if !end.timedOut || end.took < timeout || end.name != request.name {
			t.Errorf("%s whose answer the server holds was told as %+v ended after %s, timed out %v, want %+v at the timeout %s", what, end.name, end.took, end.timedOut, request.name, timeout)
		}
	}
}
