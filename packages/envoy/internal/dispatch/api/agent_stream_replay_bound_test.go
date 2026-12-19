package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withheldReplay is a session whose answer to a replay never comes: its Replay hands the context
// it is given to asked and waits for that context to end.
type withheldReplay struct {
	agentstream.Source
	asked chan<- context.Context
}

func (w withheldReplay) Replay(ctx context.Context, _ string) (agentstream.Frame, error) {
	w.asked <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

// A replay whose answer never comes ends at agentStreamReplayTimeout on the server's clock,
// whatever context the viewer's socket gave it, and answers replayUnanswered, neither
// replayNoResponder nor an answer, since a slow answer is not a missing one (replayAgentStream).
// This is the bound of Dispatch's agent-stream replay that internal/measurebounds' replay row
// cannot see: that row calls the transport's Replay under a context of its own.
//
// The server's clock is a fake that only the test moves, so the bound is read where the replay
// arms it, and the replay ends at the move to that deadline, however long a loaded machine takes.
// Until that move the replay must still be waiting, so it ends neither early nor at a deadline of
// another clock: replayAgentStream with its s.clock().WithTimeout replaced by context.WithCancel
// arms nothing and fails at the bound's check, and one that also sets a shorter deadline, or
// ends its wait before the bound, fails before the move.
func TestAReplayWhoseAnswerNeverComesEndsAtTheReplayTimeout(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	began := fake.Now()
	asked := make(chan context.Context, 1)
	done := make(chan replayAnswer, 1)
	go func() {
		replay := (&server{deps: Deps{Clock: fake}}).replayAgentStream(context.Background(), withheldReplay{asked: asked}, "ses_withheld_replay")
		done <- replay.state
	}()
	replaying := testwait.Receive(t, "the replay to ask the session", asked)
	// These come before the bound's check: a replay that ended early disarms its bound as it
	// returns, and would then read as one that armed none.
	if err := replaying.Err(); err != nil {
		t.Fatalf("the replay's wait for the session ended with %v before its bound %s", err, agentStreamReplayTimeout)
	}
	// The fake's deadline context reports its parent's Deadline, and the parent here has none, so
	// a deadline here is one of another clock that can end the wait before the bound.
	if deadline, set := replaying.Deadline(); set {
		t.Fatalf("the replay's wait for the session carries a deadline at %s, which can end it before its bound %s", deadline, agentStreamReplayTimeout)
	}
	select {
	case state := <-done:
		t.Fatalf("the replay answered state %d before its bound %s", state, agentStreamReplayTimeout)
	default:
	}
	bound := began.Add(agentStreamReplayTimeout)
	if armed := fake.Armed(); !slices.Equal(armed, []time.Time{bound}) {
		t.Fatalf("the replay that asked the session armed %v on the server's clock, want its bound %s at %s", armed, agentStreamReplayTimeout, bound)
	}
	fake.Set(bound)
	if err := replaying.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("at its bound the replay's wait for the session ended with %v, want its deadline", err)
	}
	if state := testwait.Receive(t, "the replay to answer once its bound ended its wait", done); state != replayUnanswered {
		t.Fatalf("the replay answered state %d at its bound %s, want replayUnanswered (%d)", state, agentStreamReplayTimeout, replayUnanswered)
	}
}
