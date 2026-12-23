package agentstream_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Source.Replay treats a nil frame with a nil error as an empty history, so a withheld reply must
// end with the caller context's error rather than a zero return.
func TestAReplayEndsWhenItsCallersContextEnds(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_withheld"
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	session := interruptSubscription(t, uri, seeds[sessionID], sessionID)
	fake := clocktest.New(time.Now())
	end := fake.Now().Add(time.Minute)
	ctx, cancel := fake.WithDeadline(context.Background(), end)
	t.Cleanup(cancel)
	type answer struct {
		frame agentstream.Frame
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		frame, err := agentstream.NewNATS(dispatch).Replay(ctx, sessionID)
		answered <- answer{frame: frame, err: err}
	}()
	if _, err := session.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the session never received the replay's request: %v", err)
	}
	fake.Set(end.Add(-time.Nanosecond))
	select {
	case got := <-answered:
		t.Fatalf("the replay answered %q, %v before its caller's context ended, with the session's reply withheld", got.frame, got.err)
	default:
	}
	fake.Set(end)
	got := testwait.Receive(t, "the replay to end once its caller's context ended, with the session's reply withheld", answered)
	if got.err == nil {
		t.Fatalf("the replay whose caller's context ended answered %q and no error, an empty history or a session's answer, not that end", got.frame)
	}
	if got.frame != nil || !errors.Is(got.err, ctx.Err()) || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("the replay whose caller's context ended answered %q, %v; want no frame and that context's error, %v", got.frame, got.err, ctx.Err())
	}
}
