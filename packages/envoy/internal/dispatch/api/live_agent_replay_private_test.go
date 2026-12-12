package api

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session the caller reads when its replay request starts can act in a hidden project before
// it answers. Neither that replay nor a live frame queued beside it may reach the caller's real
// socket: the view ends behind before either. The first replay must withhold its responder too;
// a retry follows the responder already sent when the first request timed out.
//
// Each row owns its Postgres database and socket server. The replay source holds the answer and
// the server's fake clock moves only to the first request's timeout and the retry, if needed.
// The hidden act commits without a notification, so only the fresh session-content read at the
// reply, not the socket's sight-moved path, can keep the replay off the socket. Its heartbeat and
// pong clocks never move, so no heartbeat recheck or deadline decides the row.
func TestAnAgentViewRechecksSessionPrivacyBeforeItsFirstOrRetriedReplay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		retry bool
	}{
		{name: "first_replay"},
		{name: "retried_replay", retry: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedRLSPeople(t, database)
			memory := agentstream.NewMemory()
			memory.SetReplay(plannerSessionID, agentstream.Frame(socketReplay))
			source := &heldReplaySource{
				Memory: memory, held: plannerSessionID,
				asked: make(chan *heldReplay, 2), release: make(chan struct{}),
			}
			release := sync.OnceFunc(func() { close(source.release) })
			testcleanup.Add(t, release)
			fake := clocktest.New(time.Now())
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, agentStream: source, clock: fake,
				liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
			}, nil)
			createAdviceProject(t, rig.handler, rlsOpen)
			createAdviceProject(t, rig.handler, rlsHush)
			makeRLSPrivate(t, database, rig.served.deps.Events, rlsHush)
			if _, err := database.Pool.Exec(t.Context(), `insert into session_owners (session_id, login) values ($1, $2)`, plannerSessionID, rlsMember); err != nil {
				t.Fatalf("tie the session to its viewer: %v", err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into session_projects (session_id, project_key) values ($1, $2)`, plannerSessionID, rlsOpen); err != nil {
				t.Fatalf("record the session's initial visible act: %v", err)
			}

			client := rig.dialBuild(t, "dev", asUser(rlsMember))
			client.subscribeAgent(t, "agent", plannerSessionID)
			initial := testwait.Receive(t, "the first replay request while the session is visible", source.asked)
			if row.retry {
				fake.Set(fake.Now().Add(agentStreamReplayTimeout))
				if data := client.agentFrame(t, "agent", agentEventResponder); data != agentResponding {
					t.Fatalf("the unanswered view opens with %s, want %s", data, agentResponding)
				}
				if err := initial.endedWith(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the first replay ended with %v, want its deadline", err)
				}
				rearm := fake.Now().Add(agentStreamWatchInterval)
				fake.AwaitArmedAt(t, "the held view's first re-arm", rearm)
				fake.Set(rearm)
				testwait.Receive(t, "the retried replay request while the session is still visible", source.asked)
			}

			// This commit changes the session's content visibility, not the viewer's project set.
			// No access notification or event can end the view before its replay's fresh check.
			if _, err := database.Pool.Exec(t.Context(), `insert into session_projects (session_id, project_key) values ($1, $2)`, plannerSessionID, rlsHush); err != nil {
				t.Fatalf("commit the session's hidden act while its replay waits: %v", err)
			}
			memory.Publish(plannerSessionID, agentstream.Frame(socketFrame))
			release()
			if reason := client.endedAs(t, "agent"); reason != liveEndedBehind {
				t.Fatalf("the view whose session became hidden ended %q, want %q before its replay or live frame", reason, liveEndedBehind)
			}
			memory.Publish(plannerSessionID, agentstream.Frame(socketFrame))
			client.quiet(t, socketQuiet, agentFrameQuietWhy, "the hidden session's replay and live frames after its view ended")
		})
	}
}
