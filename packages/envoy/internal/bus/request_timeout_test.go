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

// requestEnd is one request's end as WithRequestTimeout's function was told it.
type requestEnd struct {
	took     time.Duration
	timedOut bool
}

// A client given WithRequestTimeout bounds each request by that timeout under a caller's deadline
// far beyond it, a read of a stream and a confirmed request alike, and tells the option's function
// of each request's end: a request the server answers ends with no timeout, and one whose answer
// the server holds ends at the timeout, as context.DeadlineExceeded.
func TestARequestTimeoutBoundsEachRequestUnderALaterDeadlineAndReportsItsEnd(t *testing.T) {
	t.Parallel()
	const timeout = 200 * time.Millisecond
	ends := make(chan requestEnd, 16)
	client, server := ownServerClient(t, WithRequestTimeout(timeout, func(ctx context.Context, took time.Duration, timedOut bool) {
		if ctx.Value(requestTimeoutRow{}) != nil {
			ends <- requestEnd{took: took, timedOut: timedOut}
		}
	}))
	ctx := context.WithValue(testwait.Context(t), requestTimeoutRow{}, true)
	requests := map[string]func() error{
		"a read of a stream's state": func() error {
			_, err := client.StreamStatus(ctx, "REQUEST_TIMEOUT_ROW", "")
			return err
		},
		"a confirmed request": func() error {
			_, err := client.APIRequester().RequestWithContext(ctx, "$JS.API.INFO", nil)
			return err
		},
	}
	for what, request := range requests {
		_ = request()
		if end := testwait.Receive(t, "the end of "+what+" the server answers", ends); end.timedOut {
			t.Errorf("%s the server answered was told as ended at the timeout after %s", what, end.took)
		}
	}
	thaw := server.FreezeReplies(t)
	t.Cleanup(thaw)
	for what, request := range requests {
		held := runCall(func() (struct{}, error) { return struct{}{}, request() })
		_, err := held.await(t, what+" whose answer the server holds to end")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s whose answer the server holds ended with %v, want context.DeadlineExceeded", what, err)
		}
		end := testwait.Receive(t, "the end of "+what+" whose answer the server holds", ends)
		if !end.timedOut || end.took < timeout {
			t.Errorf("%s whose answer the server holds was told as ended after %s, timed out %v, want at the timeout %s", what, end.took, end.timedOut, timeout)
		}
	}
}
