package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const leaderlessStreamInfo = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

func answerLeaderlessInfo(t *testing.T, uri string, relay *testnats.UnansweredRelay, answers int) {
	t.Helper()
	responder := testnats.Connect(t, uri)
	t.Cleanup(responder.Close)
	leaderless := nats.NewInbox()
	if _, err := responder.Subscribe(leaderless, func(msg *nats.Msg) { _ = msg.Respond([]byte(leaderlessStreamInfo)) }); err != nil {
		t.Fatalf("subscribe the leaderless answer: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the leaderless answer's subscription: %v", err)
	}
	relay.Misdirect(0, answers, leaderless)
}

func TestAListenersStartReadIsMadeAgainAfterAnAnswerThatJetStreamHasNoLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream string
		bound        time.Duration
		read         func(client *bus.Client, fake *clocktest.Fake) error
	}{
		{"the stream check of an edge or a host's listener", bus.Stream, streamRead, func(client *bus.Client, fake *clocktest.Fake) error {
			return hostReader.present(client, fake, streamRead)
		}},
		{"the server's time", bus.Stream, streamRead, func(client *bus.Client, fake *clocktest.Fake) error {
			at, err := serverTimeAtStart(context.Background(), client, fake)
			if err == nil && at.IsZero() {
				return errors.New("the read gave no time")
			}
			return err
		}},
		{"the CI copy stream's identity", cievidence.CopiesStream, ciCopyEpochRead, func(client *bus.Client, fake *clocktest.Fake) error {
			identity := &ciCopyEpoch{logger: logging.New("test"), clock: fake}
			err := identity.bind(context.Background(), client.Connection())
			if err == nil && identity.Load() == 0 {
				return errors.New("the read gave no identity")
			}
			return err
		}},
	} {
		begin := func(t *testing.T, answers int) (*testnats.UnansweredRelay, *clocktest.Fake, <-chan error) {
			t.Helper()
			uri := testnats.URL(t)
			owner, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			if row.stream != bus.Stream {
				if _, err := owner.JS().AddStream(&nats.StreamConfig{Name: row.stream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
					t.Fatalf("make %s: %v", row.stream, err)
				}
			}
			relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO."+row.stream)
			client, err := bus.Connect([]string{relay.URL()}, heldClient(t, bus.WithStreamSubjectsRefresh(backgroundReadsHeld))...)
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			answerLeaderlessInfo(t, uri, relay, answers)
			fake := clocktest.New(time.Now())
			ended := make(chan error, 1)
			go func() { ended <- row.read(client, fake) }()
			return relay, fake, ended
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("a leader answers", func(t *testing.T) {
				t.Parallel()
				relay, _, ended := begin(t, 1)
				if err := testwait.Receive(t, "the start's read to end", ended); err != nil {
					t.Fatalf("the read that met 10008 once: %v", err)
				}
				if reads := relay.Sent(); reads != 2 {
					t.Fatalf("the start read the stream %d times, want 2: the read that met 10008 and the one after it", reads)
				}
			})
			t.Run("no leader answers", func(t *testing.T) {
				t.Parallel()
				relay, fake, ended := begin(t, 1<<20)
				testwait.Until(t, "the start to read again after 10008", func() (string, bool) {
					reads := relay.Sent()
					return fmt.Sprintf("%d reads", reads), reads >= 2
				})
				fake.Advance(row.bound)
				if err := testwait.Receive(t, "the start's read to end at its bound", ended); !bus.NoLeader(err) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the read that met 10008 until its bound = %v, want its deadline and that answer", err)
				}
			})
		})
	}
}
