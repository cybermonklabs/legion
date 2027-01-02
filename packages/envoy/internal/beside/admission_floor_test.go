package beside

import (
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// v-wake-legion, the CI block: Envoy's program confirms nothing while admission is closed. The
// real program beside the agent runs with a real NATS server and the real listener; the agent is
// in a turn. The launcher closes turn admission, and then a message comes to the agent's session.
// The program offers it, the launcher refuses it as admission closed, and the program offers it
// again after its wait; through more than twice that wait the agent's session consumer holds the
// message delivered and its acknowledgement floor below the message's sequence, so a suspend
// then keeps it for the wake. Once admission opens, the launcher takes the message and saves it,
// and the floor passes it. The control is a plant of the program that settles a message the
// launcher refused as admission closed: the floor passes the message while admission is closed,
// and the test fails.
func TestEnvoysProgramConfirmsNothingWhileAdmissionIsClosed(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.send(t, 1)

	js, err := testnats.Connect(t, p.server.NATSURL()).JetStream()
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(hubSession)
	require.True(t, ok)
	var info *nats.ConsumerInfo
	testwait.Eventually(t, "the session consumer to deliver the message to the program", func() bool {
		info, err = js.ConsumerInfo(bus.Stream, name)
		return err == nil && info.Delivered.Stream > 0
	})
	message := info.Delivered.Stream
	testwait.Eventually(t, "the program to offer the message to the closed launcher", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.asked >= 1
	})
	for until := time.Now().Add(2*closedWait + time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		info, err = js.ConsumerInfo(bus.Stream, name)
		require.NoError(t, err)
		if info.AckFloor.Stream >= message {
			t.Fatalf("while admission is closed the session consumer's acknowledgement floor is %d, at or past the message's sequence %d: Envoy's program confirmed the message",
				info.AckFloor.Stream, message)
		}
	}
	p.mu.Lock()
	asked := p.asked
	p.mu.Unlock()
	require.Greater(t, asked, 1, "the program offered the message once while admission was closed, so no closed answer was taken and offered again")
	saved, waiting := p.texts()
	require.Empty(t, saved, "the launcher saved a message while admission was closed")
	require.Empty(t, waiting, "the launcher holds a message while admission was closed")

	p.mu.Lock()
	p.closed = false
	p.mu.Unlock()
	p.awaitWaiting(t, 1)
	p.save()
	p.awaitConfirmed(t)
	info, err = js.ConsumerInfo(bus.Stream, name)
	require.NoError(t, err)
	require.GreaterOrEqual(t, info.AckFloor.Stream, message, "after the open and the save the floor is still below the message")
	saved, _ = p.texts()
	require.Equal(t, p.sent, saved)
}
