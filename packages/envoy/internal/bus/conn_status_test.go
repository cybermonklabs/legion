package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func proxiedClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := Connect([]string{hold.URL()}, options...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	testnats.OwnConnectTimeout(t, client.Connection())
	return client, hold
}

func awaitHeld(t *testing.T, held <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "a reconnect's CONNECT to reach the server through the hold", held)
}

func TestARequestDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t, withLossAtOnce())
	awaitHeld(t, hold.Hold())
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	var sends atomic.Int64
	answered := make(chan error, 1)
	go func() {
		_, err := RequestOnConnection(ctx, client, func(context.Context) (struct{}, error) {
			sends.Add(1)
			return struct{}{}, nil
		})
		answered <- err
	}()
	err := testwait.Receive(t, "an answer of a request made during the held handshake (one that waits for nats.go's connection lock, which the handshake holds, gives none)", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || sends.Load() != 0 {
		t.Fatalf("a request made during the held handshake answered %v (unsent: %t) after %d sends, want ErrRequestLostWithConnection, unsent, and no send", err, RequestUnsent(err), sends.Load())
	}
	select {
	case <-hold.Ended():
		t.Fatal("the request answered only once the held handshake had ended")
	default:
	}
}

func TestASessionConsumerCallDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_held_handshake"
	url := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{url}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartHandshakeHold(t, url)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers through the handshake hold: %v", err)
	}
	t.Cleanup(consumers.Close)
	testnats.OwnConnectTimeout(t, consumers.client.Connection())
	t.Cleanup(hold.Release)
	filter := []string{contracts.AgentSubject(contracts.NoProject, sessionID)}
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	start, err := consumers.Ensure(ctx, sessionID, filter, 0)
	if err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}

	awaitHeld(t, hold.Hold())
	calls := []struct {
		name string
		call func(context.Context) error
	}{
		{"the stream read", func(ctx context.Context) error { _, err := consumers.StreamID(ctx); return err }},
		{"a consumer create or update", func(ctx context.Context) error { _, err := consumers.Ensure(ctx, sessionID, filter, 0); return err }},
		{"a filter write", func(ctx context.Context) error { _, err := consumers.UpdateFilter(ctx, sessionID, filter); return err }},
		{"a consumer list", func(ctx context.Context) error { _, _, err := consumers.ListSessionConsumers(ctx); return err }},
		{"a pull", func(ctx context.Context) error {
			pull, err := consumers.Pull(ctx, sessionID, start.Name, nil)
			if err == nil {
				pull.Stop()
			}
			return err
		}},
		{"a consumer delete", func(ctx context.Context) error { _, err := consumers.Delete(ctx, sessionID, nil); return err }},
	}
	var lost error
	for _, call := range calls {
		answered := make(chan error, 1)
		go func() { answered <- call.call(ctx) }()
		err := testwait.Receive(t, "an answer of "+call.name+" made during the held handshake (one that waits for nats.go's connection lock, which the handshake holds, gives none)", answered)
		var answer *connectionLost
		if !errors.As(err, &answer) || !answer.unsent || answer.cause != nil {
			t.Fatalf("%s made during the held handshake answered %v, want ErrRequestLostWithConnection at once, unsent", call.name, err)
		}
		select {
		case <-hold.Ended():
			t.Fatalf("%s answered only once the held handshake had ended", call.name)
		default:
		}
		lost = err
	}

	hold.Release()
	if !Reconnected(ctx, lost) {
		t.Fatal("Reconnected did not report the connection back once the hold ended")
	}
	if !natsReadsConnected(consumers.client) {
		t.Fatal("Reconnected reported the connection back and the client is not connected")
	}
	var id string
	if err := madeAgainOnceBack(ctx, func() (err error) {
		id, err = consumers.StreamID(ctx)
		return err
	}); err != nil || id == "" {
		t.Fatalf("the stream read made once the connection was back answered %q, %v", id, err)
	}
}
