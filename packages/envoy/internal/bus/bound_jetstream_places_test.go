package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the answer must fit within heldBound and heldMargin while the lock is held.
func TestALegacyJetStreamReadNamesItsContextEndDuringAHeldHandshake(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	js, err := JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	named := "bus: " + ErrReconnecting.Error()
	rows := []heldRow{
		atBound("named request", named, func(ctx context.Context) error {
			_, err := js.StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
		atBound("refusal-reading request", named, func(ctx context.Context) error {
			_, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
	}
	hold.HoldReconnect(t, conn)
	answerByName(t, hold, conn, rows)
	releaseUntilConnected(t, hold, conn)
}

const jetStreamPlaceWait = 10 * time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the rows bound the bus's answer to 100 ms after nats.go reports the drop.
func TestALegacyJetStreamWrapperRequestEndsAtTheDrop(t *testing.T) {
	for _, row := range []struct {
		name, subject string
		call          func(context.Context, nats.JetStreamContext) error
	}{
		{"StreamInfo", jsAPI("STREAM.INFO", Stream), func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := js.StreamInfo(Stream, nats.Context(ctx))
			return err
		}},
		{"ConsumerInfo", jsAPI("CONSUMER.INFO", Stream, "withheld"), func(_ context.Context, js nats.JetStreamContext) error {
			_, err := js.ConsumerInfo(Stream, "withheld")
			return err
		}},
		{"Publish", contracts.LegacyAgentSubject("ses_wrapper_publish"), func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := js.Publish(contracts.LegacyAgentSubject("ses_wrapper_publish"), []byte("stored"), nats.Context(ctx))
			return err
		}},
	} {
		for _, refusals := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refusals=%t", row.name, refusals), func(t *testing.T) {
				client, proxy, arrived := jetStreamPlaceClient(t, row.subject)
				js, err := jetStreamOn(client.Connection(), 0, nats.MaxWait(jetStreamPlaceWait))
				if err != nil {
					t.Fatal(err)
				}
				if refusals {
					js = client.readsOwnRefusals(client.Connection(), js)
				}
				ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
				defer cancel()
				proxy.FreezeServerReplies()
				answered := make(chan jetStreamPlaceAnswer, 1)
				go func() {
					err := row.call(ctx, js)
					answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
				}()
				awaitJetStreamPlaceSend(t, answered, arrived, "the request to reach the server while its reply is frozen")
				requireJetStreamPlaceLoss(t, client, proxy, answered)
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestARoleLaneForwardEndsAtTheDrop(t *testing.T) {
	forwardClient := func(t *testing.T) (*Client, *testnats.Proxy, *testnats.ReplyHold) {
		t.Helper()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		proxy := testnats.StartProxy(t, hold.URL())
		client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
			WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		t.Cleanup(proxy.Restore)
		return client, proxy, hold
	}
	t.Run("publish", func(t *testing.T) {
		subject := contracts.LegacyAgentSubject("ses_forward_publish")
		client, proxy, hold := forwardClient(t)
		held := hold.HoldFlush(subject)
		proxy.FreezeServerReplies()
		answered := make(chan jetStreamPlaceAnswer, 1)
		go func() {
			forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-publish", jetStreamPlaceWait, Keep{})
			if forward != nil {
				defer func() { _, _ = forward.Wait() }()
			}
			answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
		}()
		awaitJetStreamPlaceSend(t, answered, held.Withheld(), "the PONG of the forward's pending flush to be withheld")
		requireJetStreamPlaceLoss(t, client, proxy, answered)
	})
	t.Run("wait", func(t *testing.T) {
		subject := contracts.LegacyAgentSubject("ses_forward_wait")
		client, proxy, hold := forwardClient(t)
		held := hold.Hold(subject)
		forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-wait", jetStreamPlaceWait, Keep{})
		if err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the stream acknowledgement to be withheld", held.Withheld())
		proxy.FreezeServerReplies()
		answered := make(chan jetStreamPlaceAnswer, 1)
		go func() {
			_, err := forward.Wait()
			answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
		}()
		requireJetStreamPlaceLoss(t, client, proxy, answered)
	})
}

type jetStreamPlaceAnswer struct {
	err error
	at  time.Time
}

func jetStreamPlaceClient(t *testing.T, subject string) (*Client, *testnats.Proxy, <-chan struct{}) {
	t.Helper()
	client, proxy := jetStreamPlaceProxied(t)
	return client, proxy, jetStreamPlaceArrivals(t, subject)
}

func jetStreamPlaceProxied(t *testing.T) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	return client, proxy
}

func jetStreamPlaceArrivals(t *testing.T, subject string) <-chan struct{} {
	t.Helper()
	observer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(observer.Close)
	arrived := make(chan struct{}, 1)
	if _, err := observer.Subscribe(subject, func(*nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return arrived
}

func awaitJetStreamPlaceSend(t *testing.T, answers <-chan jetStreamPlaceAnswer, arrived <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-arrived:
	case got := <-answers:
		t.Fatalf("the call answered %v before %s", got.err, what)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for %s", what)
	}
}

func requireJetStreamPlaceLoss(t *testing.T, client *Client, proxy *testnats.Proxy, answered <-chan jetStreamPlaceAnswer) {
	t.Helper()
	report := watchDropReport(t, client.Connection())
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the request's answer after the cut", answered)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request answered %v, want ErrRequestLostWithConnection", got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if client.Connection().IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
