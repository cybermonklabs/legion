//go:build testhooks

package api

import (
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// refusedSocketRig is a live socket rig whose person a row ends (endableIdentity), with its checks
// on fake, the server's clock, its pings on pings and its read deadlines on a fake no one moves,
// and its writer's picks held by writer.
type refusedSocketRig struct {
	*liveSocketRig
	person *endableIdentity
	fake   *clocktest.Fake
	pings  *clocktest.Fake
	writer *pickHold
	events *fakeLiveKind
}

func newRefusedSocketRig(t *testing.T, listen func(net.Listener) net.Listener) *refusedSocketRig {
	t.Helper()
	rig := &refusedSocketRig{
		person: &endableIdentity{}, fake: clocktest.New(time.Now()), pings: clocktest.New(time.Now()),
		writer: newPickHold(t), events: newFakeLiveKind(1, 0),
	}
	rig.liveSocketRig = newLiveSocketRig(t, testServerOptions{
		identity: rig.person, clock: rig.fake, liveSocketClock: clocktest.Held(), liveSocketPingClock: rig.pings,
		liveKinds: map[string]liveKind{liveEventsView: rig.events.kind(true)},
	}, listen)
	rig.served.liveWriterBeforePick = rig.writer.beforePick
	return rig
}

// openHeld opens a socket with its writer held at its first, idle, pick, and answers the page, the
// socket, and the count of the pings the page has read.
func (rig *refusedSocketRig) openHeld(t *testing.T) (*socketClient, *liveSocket, *atomic.Int32) {
	t.Helper()
	rig.person.ended.Store(false)
	rig.writer.holdNext()
	client := rig.openBuild(t, gws.DefaultDialer, "dev", nil)
	pinged := &atomic.Int32{}
	client.conn.SetPingHandler(func(string) error {
		pinged.Add(1)
		return nil
	})
	client.read()
	socket := rig.sockets(t, 1)[0]
	if state := rig.writer.waitHeld(t); state != pickIdle {
		t.Fatalf("the new socket's writer was held at %d, want its idle pick", state)
	}
	return client, socket, pinged
}

// refuse ends the person and moves the server's clock to the socket's next check, which refuses
// them and cancels the socket's context, and waits for that end.
func (rig *refusedSocketRig) refuse(t *testing.T, socket *liveSocket) {
	t.Helper()
	rig.person.ended.Store(true)
	next := rig.fake.Now().Add(rig.served.deps.CredentialCheck)
	awaitArmedAt(t, rig.fake, "the socket's next check", next)
	rig.fake.Set(next)
	testwait.Receive(t, "the socket's context to end at the check that refused its person", socket.ctx.Done())
}

// The live socket's writer reads its context before each data frame, and once that has ended, as
// a refused check ends it, closes with 1008 and writes nothing more: no hub frame, no stream frame,
// no stream frame its pick took ahead of a hub frame, and no heartbeat's ping or frame. Go's
// select picks at random among the cases ready at once, so each row of the first, second and
// fourth holds the writer at its pick, ends the context, puts the frame where the writer finds it
// and lets the writer go, eight times: a writer that trusts the pick writes the frame about half
// the time, and passes all eight one time in 256. The taken frame's row is held at its own
// moment: once a pick has taken a stream frame ahead of a hub frame (tried up to 64 times), the
// writer is held inside the hub frame's write (heldWrites), the context ended, and the write let
// go; the page reads the hub frame, whose write began before the end, and then the close.
func TestTheLiveSocketWritesNoDataFrameOnceItsContextIsDone(t *testing.T) {
	t.Parallel()
	const rounds = 8
	hubFrame := liveRefusal("hub", "INVALID_FRAME", "a frame on the hub's queue")
	streamFrame := LiveEventFrame{Type: "event", Sub: "stream", ID: "1", Event: json.RawMessage(`{}`)}
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, rig *refusedSocketRig, socket *liveSocket)
	}{
		{"a queued frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			if !socket.Send(hubFrame) {
				t.Fatal("the hub's queue took no frame")
			}
		}},
		{"a stream frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			socket.stream <- liveStreamFrame{from: &liveSubscriptionStream{socket: socket}, frame: streamFrame}
		}},
		{"the heartbeat frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			next := rig.pings.Now().Add(defaultStreamHeartbeat)
			rig.pings.AwaitArmedAt(t, "the socket's first heartbeat", next)
			rig.pings.Set(next)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedSocketRig(t, nil)
			for round := range rounds {
				client, socket, pinged := rig.openHeld(t)
				rig.refuse(t, socket)
				row.ready(t, rig, socket)
				rig.writer.release()
				code, messages := client.closeCode(t)
				if code != gws.ClosePolicyViolation || messages != 0 || pinged.Load() != 0 {
					t.Fatalf("round %d: the socket whose context ended with %s ready closed with %d after %d frames and %d pings, want 1008 after none",
						round, row.name, code, messages, pinged.Load())
				}
				rig.sockets(t, 0)
			}
		})
	}
	t.Run("a stream frame the pick took ahead of a hub frame", func(t *testing.T) {
		t.Parallel()
		held := &heldWrites{}
		rig := newRefusedSocketRig(t, held.listen)
		client, socket, _ := rig.openHeld(t)
		for attempt := 0; ; attempt++ {
			if attempt == 64 {
				t.Fatal("in 64 picks with a hub frame and a stream frame ready the writer never took the stream frame first")
			}
			socket.Send(hubFrame)
			socket.stream <- liveStreamFrame{from: &liveSubscriptionStream{socket: socket}, frame: streamFrame}
			rig.writer.holdNext()
			rig.writer.release()
			if rig.writer.waitHeld(t) == pickTaken {
				break
			}
			// The pick took the hub frame, and both went out in order.
			client.refusal(t, "hub", "INVALID_FRAME")
			client.event(t, "stream")
		}
		held.hold(t)
		rig.writer.release()
		waitUntil(t, "the writer held inside the hub frame's write", func() bool { return held.waiting.Load() > 0 })
		rig.refuse(t, socket)
		held.release()
		client.refusal(t, "hub", "INVALID_FRAME")
		if code, messages := client.closeCode(t); code != gws.ClosePolicyViolation || messages != 0 {
			t.Fatalf("the socket whose context ended with a taken stream frame waiting closed with %d after %d more frames, want 1008 after none", code, messages)
		}
	})
}

// A frame the page sends once its socket's context has ended, as a refused check ends it, starts
// no subscription and ends none: the writer is held so the socket is still open, the page sends a
// subscribe and an unsubscribe, and then a frame of no known type, whose refusal on the hub's
// queue says the read loop has taken every frame before it. No subscription started, and once the
// writer is let go the socket closes with 1008 and writes nothing, the refusal included.
func TestTheLiveSocketTakesNoSubscribeOnceItsCredentialIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRefusedSocketRig(t, nil)
	client, socket, _ := rig.openHeld(t)
	rig.refuse(t, socket)
	client.send(t, liveSubscribe("events", eventsView(), ""))
	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "events"})
	client.sendText(t, []byte(`{"type":"marker","sub":"marker"}`))
	waitUntil(t, "the refusal of the frame sent after the subscribe on the hub's queue", func() bool { return len(socket.queue) == 1 })
	rig.events.none(t, "a subscribe read once the socket's caller was refused")
	rig.writer.release()
	if code, messages := client.closeCode(t); code != gws.ClosePolicyViolation || messages != 0 {
		t.Fatalf("the refused socket closed with %d after %d frames, want 1008 after none", code, messages)
	}
}
