package beside

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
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
	// The message's own sequence is that of its copy on a subject of the session consumer's filter:
	// other messages on that filter, such as a notice to the session, take sequences too, and the
	// program confirms those at once.
	message := testwait.Until(t, "the message's copy on a subject of the agent's session consumer", func() (uint64, bool) {
		info, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			return 0, false
		}
		return sequenceOf(js, info.Config, p.sent[0])
	})
	testwait.Eventually(t, "the session consumer to deliver the message to the program", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, name)
		return err == nil && info.Delivered.Stream >= message
	})
	if first, err := js.ConsumerInfo(bus.Stream, name); err == nil {
		t.Logf("DIAG message %d delivered:\n%s", message, consumerState(js, first))
	}
	testwait.Eventually(t, "the program to offer the message to the closed launcher", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.asked >= 1
	})
	var info *nats.ConsumerInfo
	for until := time.Now().Add(2*closedWait + time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		info, err = js.ConsumerInfo(bus.Stream, name)
		require.NoError(t, err)
		if info.AckFloor.Stream >= message {
			t.Fatalf("while admission is closed the session consumer's acknowledgement floor is %d, at or past the message's sequence %d: Envoy's program confirmed the message\n%s",
				info.AckFloor.Stream, message, consumerState(js, info))
		}
	}
	t.Logf("DIAG after the closed wait:\n%s", consumerState(js, info))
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

// sequenceOf is the stream sequence of the copy of the message text on a subject that the consumer's
// filter takes.
func sequenceOf(js nats.JetStreamContext, config nats.ConsumerConfig, text string) (uint64, bool) {
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return 0, false
	}
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if err == nil && subjectIn(msg.Subject, filtersOf(config)) && bytes.Contains(msg.Data, []byte(text)) {
			return seq, true
		}
	}
	return 0, false
}

func filtersOf(config nats.ConsumerConfig) []string {
	if len(config.FilterSubjects) > 0 {
		return config.FilterSubjects
	}
	return []string{config.FilterSubject}
}

func subjectIn(subject string, filters []string) bool {
	for _, filter := range filters {
		s, f := strings.Split(subject, "."), strings.Split(filter, ".")
		matches := len(s) == len(f)
		for at, token := range f {
			if token == ">" {
				matches = len(s) > at
				break
			}
			if at >= len(s) || token != "*" && token != s[at] {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// consumerState says what a failed check needs: the consumer's position and the stream's messages.
func consumerState(js nats.JetStreamContext, info *nats.ConsumerInfo) string {
	var out strings.Builder
	fmt.Fprintf(&out, "consumer %s created %s filters %q: delivered %d, ack floor %d, ack pending %d, pending %d, redelivered %d\n",
		info.Name, info.Created.Format(time.RFC3339Nano), filtersOf(info.Config), info.Delivered.Stream, info.AckFloor.Stream,
		info.NumAckPending, info.NumPending, info.NumRedelivered)
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		fmt.Fprintf(&out, "the stream: %v\n", err)
		return out.String()
	}
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if err != nil {
			fmt.Fprintf(&out, "%d: %v\n", seq, err)
			continue
		}
		data := msg.Data
		if len(data) > 240 {
			data = data[:240]
		}
		fmt.Fprintf(&out, "%d %s: %s\n", seq, msg.Subject, data)
	}
	return out.String()
}
