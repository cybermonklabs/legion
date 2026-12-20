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

func (w withheldReplay) Replay(ctx context.Context, _ string, _ []string) (agentstream.Frame, error) {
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
// The server's clock is a fake that only the test moves, and the test runs in a synctest bubble.
// When the replay asks the session, the test reads that its wait has not ended and carries no
// deadline, that it has not answered, and that it has armed only its bound on the fake. Idle then
// lets the bubble's clock pass the whole bound while the fake stands still, and the test reads the
// same state again. Only then does it move the fake to the bound, where the wait ends at its
// deadline and the replay answers replayUnanswered.
func TestAReplayWhoseAnswerNeverComesEndsAtTheReplayTimeout(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(time.Now())
		bound := fake.Now().Add(agentStreamReplayTimeout)
		asked := make(chan context.Context, 1)
		done := make(chan replayAnswer, 1)
		// Every way out of the test ends the withheld replay, so a failure reads by its name and
		// not as a bubble whose goroutine never ends.
		viewer, leave := context.WithCancel(t.Context())
		defer leave()
		go func() {
			replay := (&server{deps: Deps{Clock: fake}}).replayAgentStream(viewer, withheldReplay{asked: asked}, "ses_withheld_replay", nil)
			done <- replay.state
		}()
		replaying := testwait.Receive(t, "the replay to ask the session", asked)
		// The fake's deadline context reports its parent's Deadline, and the parent here has none,
		// so a deadline here is one of another clock that can end the wait before the bound.
		if deadline, set := replaying.Deadline(); set {
			t.Fatalf("the replay's wait for the session carries a deadline at %s, which can end it before its bound %s", deadline, agentStreamReplayTimeout)
		}
		stillWaiting := func(when string) {
			t.Helper()
			// These come before the bound's check: a replay that ended early disarms its bound as
			// it returns, and would then read as one that armed none.
			if err := replaying.Err(); err != nil {
				t.Fatalf("%s, the replay's wait for the session ended with %v before its bound %s", when, err, agentStreamReplayTimeout)
			}
			select {
			case state := <-done:
				t.Fatalf("%s, the replay answered state %d before its bound %s", when, state, agentStreamReplayTimeout)
			default:
			}
			if armed := fake.Armed(); !slices.Equal(armed, []time.Time{bound}) {
				t.Fatalf("%s, the replay armed %v on the server's clock, want its bound %s at %s", when, armed, agentStreamReplayTimeout, bound)
			}
		}
		stillWaiting("when the replay asked the session")
		testwait.Idle(t, agentStreamReplayTimeout, "replayAgentStream arms its bound on the server's clock (s.clock().WithTimeout), which Idle does not move; "+
			"a timer of the time package that it armed itself, due within agentStreamReplayTimeout, has fired by the end of this span and ended the wait before its bound")
		stillWaiting(agentStreamReplayTimeout.String() + " on the bubble's clock after the replay asked the session, with the server's clock standing still")
		fake.Set(bound)
		if err := replaying.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("at its bound the replay's wait for the session ended with %v, want its deadline", err)
		}
		if state := testwait.Receive(t, "the replay to answer once its bound ended its wait", done); state != replayUnanswered {
			t.Fatalf("the replay answered state %d at its bound %s, want replayUnanswered (%d)", state, agentStreamReplayTimeout, replayUnanswered)
		}
	})
}
