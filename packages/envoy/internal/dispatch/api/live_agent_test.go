package api

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// plannerSessionID is the session whose conversation the agent views below watch: an agent view
// names a session uuid.
const plannerSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"

// reviewerSessionID is a second session, for a page watching two at once.
const reviewerSessionID = "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"

// agentFrame reads the next frame but a heartbeat, which must be sub's agent frame named event, and
// answers its data.
func (c *socketClient) agentFrame(t *testing.T, sub, event string) string {
	t.Helper()
	frame := c.next(t, "the "+event+" of "+sub)
	agent, ok := frame.(LiveAgentFrame)
	if !ok || agent.Sub != sub || agent.Event != event {
		t.Fatalf("frame = %+v, want the %s of %s", frame, event, sub)
	}
	return string(agent.Data)
}

// endedAs reads the next frame but a heartbeat, which must end sub, and answers its reason.
func (c *socketClient) endedAs(t *testing.T, sub string) string {
	t.Helper()
	return endedReasonOf(t, c.next(t, "the end of "+sub), sub)
}

// endedReasonOf answers the reason of frame, which must end sub.
func endedReasonOf(t *testing.T, frame any, sub string) string {
	t.Helper()
	ended, ok := frame.(LiveEnded)
	if !ok || ended.Sub != sub {
		t.Fatalf("frame = %+v, want the end of %s", frame, sub)
	}
	return ended.Reason
}

// subscribeAgent subscribes sub to session's conversation.
func (c *socketClient) subscribeAgent(t *testing.T, sub, session string) {
	t.Helper()
	c.send(t, liveSubscribe(sub, agentView(session), ""))
}

// refusedViewWhy is the why of the span a test holds after the socket refused an agent view
// (testwait.Span).
const refusedViewWhy = "a view the kind refused yet started would send from a goroutine of its own, which no state the test reads " +
	"reports before it runs, no later frame of the page is ordered after (the socket answers a page's frame on the hub's queue, " +
	"which its writer sends ahead of the stream's, and another view's frames come from a goroutine of their own), " +
	"and synctest cannot wait for, since the socket's server does real network I/O"

func TestAgentStreamRelayOnlyMeasuresValidLiveTiming(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.UnixMilli(1000))
	var wire agentFrameWire
	for _, row := range []struct {
		name, input, want string
		millis            int64
		measured          bool
	}{
		{
			name:     "tool result",
			input:    `{"v":1,"kind":"tool-result","publishedAt":980}`,
			want:     `{"v":1,"kind":"tool-result","publishedAt":980,"relayedAt":1000}`,
			millis:   20,
			measured: true,
		},
		{
			name:     "same millisecond",
			input:    `{"v":1,"kind":"message","publishedAt":1000}`,
			want:     `{"v":1,"kind":"message","publishedAt":1000,"relayedAt":1000}`,
			measured: true,
		},
		{
			name:  "missing publish stamp",
			input: `{"v":1,"kind":"message","relayedAt":900}`,
			want:  `{"v":1,"kind":"message"}`,
		},
		{
			name:  "malformed publish stamp",
			input: `{"v":1,"kind":"message","publishedAt":{"relayedAt":950},"relayedAt":900}`,
			want:  `{"v":1,"kind":"message","publishedAt":{"relayedAt":950}}`,
		},
		{
			name:  "duplicate publish stamp cannot be measured",
			input: `{"v":1,"kind":"message","publishedAt":900,"published\u0041t":950}`,
			want:  `{"v":1,"kind":"message","publishedAt":900,"published\u0041t":950}`,
		},
		{
			name:   "publisher clock ahead",
			input:  `{"v":1,"kind":"message","publishedAt":1001}`,
			want:   `{"v":1,"kind":"message","publishedAt":1001,"relayedAt":1000}`,
			millis: -1,
		},
		{
			name:     "only the relay can set its stamp",
			input:    `{"relayed\u0041t":1,"relayedAt":2,"v":1,"kind":"messag\u0065","relayedAt":3,"publishedAt":950}`,
			want:     `{"v":1,"kind":"messag\u0065","publishedAt":950,"relayedAt":1000}`,
			millis:   50,
			measured: true,
		},
		{
			name:  "control frame",
			input: `{"v":1,"kind":"context","publishedAt":950}`,
			want:  `{"v":1,"kind":"context","publishedAt":950}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, timing := wire.prepare([]byte(row.input))
			var millis int64
			var measured bool
			if timing.closing != 0 {
				got, millis, measured = timing.relay(got, fake.Now())
			}
			if string(got) != row.want || millis != row.millis || measured != row.measured {
				t.Fatalf("got %s, %d ms, measured=%t; want %s, %d ms, measured=%t",
					got, millis, measured, row.want, row.millis, row.measured)
			}
		})
	}
}

func TestAgentStreamReportsADeploymentWithNoRelay(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.subscribeAgent(t, "agent", plannerSessionID)
	client.refusal(t, "agent", "STREAM_UNAVAILABLE")
}

// paddedFrame is a frame of exactly size bytes that names its place in the sequence.
func paddedFrame(seq, size int) agentstream.Frame {
	head := fmt.Sprintf(`{"seq":%d,"pad":"`, seq)
	return agentstream.Frame(head + strings.Repeat("x", size-len(head)-len(`"}`)) + `"}`)
}

// agentFrameOf reads the subscription's next frame, which must be agent's frame named event, and
// answers its data.
func agentFrameOf(t *testing.T, stream *gatedStream, event string) string {
	t.Helper()
	frame, ok := stream.next(t, "the "+event+" of agent").(LiveAgentFrame)
	if !ok || frame.Sub != "agent" || frame.Event != event {
		t.Fatalf("frame = %+v, want the %s of agent", frame, event)
	}
	return string(frame.Data)
}

// agentViewLossBound is how long an agent view that is open when Dispatch's agent-stream NATS
// connection drops may stay open after the NATS client reports the drop.
const agentViewLossBound = 2 * time.Second

// endedAsBy answers the reason of the frame arrived sends (a socket's arrival), which must end sub,
// or false where arrived has sent nothing by deadline, on the wall clock (testwait.Within).
func endedAsBy(t *testing.T, arrived <-chan socketArrival, sub string, deadline time.Time) (string, bool) {
	t.Helper()
	arrival, came := testwait.Within(arrived, time.Until(deadline))
	if !came {
		return "", false
	}
	if arrival.ended {
		t.Fatalf("the socket ended (%v) waiting for the end of %s", arrival.err, sub)
	}
	return endedReasonOf(t, decodeSocketFrame(t, arrival.data), sub), true
}

// Core NATS keeps nothing: a frame a session publishes while Dispatch's agent-stream connection is
// down reaches no view, and nats.go's reconnect resumes each subscription with no word of what it
// missed. A page can prove two frames adjacent only within one subscription, so the loss ends
// every view that was open, as behind, as a view that fell past its budget ends, within
// agentViewLossBound of the moment the NATS client reports the disconnect, and the page's
// subscribe rebuilds it from the session's replay once the connection is back.
//
// The connection is Dispatch's own, dialled with cmd/dispatch's options to a real NATS server
// through a proxy the test cuts, and each view, one on each of two sockets, has read its responder
// before the cut. The bound runs from just before the cut: the client cannot report the disconnect
// before it, so a view that has ended by then has ended within the bound of the report too. Each
// socket's next frame is taken as the socket reads it (arrival), so neither view's end waits on the
// test's read of the other's. The server's clock is a fake no one moves, so no re-arm of a view
// runs here.
//
//nolint:paralleltest // it holds each view's end to agentViewLossBound's 2 s after the cut of the NATS connection, a wall-clock bound the load of the tests beside it could make it miss.
func TestEveryOpenAgentViewEndsAsBehindWhenDispatchsNATSConnectionDrops(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn := dialShutdownAgentStream(t, proxy.URL())
	rig := newLiveSocketRig(t, testServerOptions{agentStream: agentstream.NewNATS(conn), clock: clocktest.New(time.Now())}, nil)
	clients := []*socketClient{rig.dialBuild(t, "dev", asUser("alice")), rig.dialBuild(t, "dev", asUser("alice"))}
	arrivals := make([]<-chan socketArrival, len(clients))
	for index, client := range clients {
		client.subscribeAgent(t, "agent", plannerSessionID)
		client.agentFrame(t, "agent", agentEventResponder)
		arrivals[index] = client.arrival()
	}

	reports := conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED)
	testcleanup.Add(t, func() { conn.RemoveStatusListener(reports) })
	deadline := time.Now().Add(agentViewLossBound)
	proxy.Cut()
	for index, arrived := range arrivals {
		reason, ended := endedAsBy(t, arrived, "agent", deadline)
		if !ended {
			status := testwait.Receive(t, "Dispatch's NATS client to report the disconnect", reports)
			t.Fatalf("the view on socket %d was still open %s after the cut of Dispatch's NATS connection, which its client reported (%s), want it ended behind by then",
				index+1, agentViewLossBound, status)
		}
		if reason != liveEndedBehind {
			t.Fatalf("the view on socket %d ended %q once Dispatch's NATS connection dropped, want behind", index+1, reason)
		}
	}
	testwait.Receive(t, "Dispatch's NATS client to report the disconnect", reports)
}

// heldReplay is one replay request of the held session.
type heldReplay struct {
	mu sync.Mutex
	// ended is the error the request ended with, its context's, and nil while it still waits.
	ended error
}

// end records how the request ended.
func (r *heldReplay) end(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = err
}

// endedWith is the error the request ended with, its context's, and nil while it still waits.
func (r *heldReplay) endedWith() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

// armedCountAt counts the timers due at at that are pending on fake now, so a row that waits for
// one more there counts past any timer of the server's own already due at the same moment.
func armedCountAt(fake *clocktest.Fake, at time.Time) int {
	count := 0
	for _, armed := range fake.Armed() {
		if armed.Equal(at) {
			count++
		}
	}
	return count
}
