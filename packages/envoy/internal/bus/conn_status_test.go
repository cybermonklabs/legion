package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// proxiedClient is a client of its own through a handshake hold of its own (testnats.HandshakeHold),
// whose connection's handshakes nats.go's own timeout does not end before the test's waits give up
// (testnats.OwnConnectTimeout, testwait.UntilGiveUp), so a held handshake lasts until the row
// releases the hold. While the test's give-up is still ahead, its request wait (WithRequestWait)
// and start hang guard are the time left to that give-up (answered), unless options set a wait of
// their own. The hold is released and the proxy restored before the client closes, since
// nats.go's Close waits for its connection lock, which a held handshake holds.
func proxiedClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client, err := Connect([]string{hold.URL()}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	testnats.OwnConnectTimeout(t, client.Connection())
	return client, hold
}

// awaitHeld waits until held, the channel a handshake hold's Hold or HoldNext returns, is closed: a
// client's CONNECT has reached the server through the hold, so its handshake is held.
func awaitHeld(t *testing.T, held <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "a reconnect's CONNECT to reach the server through the hold", held)
}

// A request through RequestOnConnection on a client whose callers can hold a lock
// (withLossAtOnce), made while the hub holds the handshake of its connection's reconnect, is not
// sent, and answers ErrRequestLostWithConnection, unsent, while the handshake is still held:
// connForRequest reads the connection's status within ConnLockWait (upWithinLockWait), where
// nats.go's own Status waits for its connection lock, which the handshake holds.
//
// The control is this row with connForRequest waiting through ensureConnWithContext on such a
// client: the request gives no answer while the handshake is held, and the row fails at the test's
// deadline.
func TestARequestDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := proxiedClient(t, withLossAtOnce())
	awaitHeld(t, hold.Hold())
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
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
	// A give-up leaves the hold's release to proxiedClient's cleanup, which runs before the
	// client's close.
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

// A session consumer call made while the hub holds the handshake of its connection's reconnect
// answers ErrRequestLostWithConnection at once, unsent, while the handshake is still held: its
// caller holds the session's lock, the shared stream read or a relay's restart turn, and releases
// it before it waits for the connection (Reconnected). nats.go holds its connection lock through
// the whole handshake (doReconnect, nats.go v1.55.0 :3554-3581), as a hub whose auth service has not
// answered the CONNECT holds it for its authorization timeout; the call reads the connection's
// status within ConnLockWait (connForRequest, upWithinLockWait), so it waits for nats.go's lock at
// most that long. Each kind of request the client's calls make under a session's lock or a relay's
// turn has a row, as in lossAtOnceRow. Once the hold is released the handshake ends, Reconnected
// reports the connection back, and the call answers.
//
// The control is this row with connForRequest waiting through ensureConnWithContext: the first
// call, the stream read, gives no answer while the handshake is held, and the row fails at the
// test's deadline.
func TestASessionConsumerCallDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_held_handshake"
	url := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartHandshakeHold(t, url)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers through the handshake hold: %v", err)
	}
	t.Cleanup(consumers.Close)
	testnats.OwnConnectTimeout(t, consumers.client.Connection())
	t.Cleanup(hold.Release)
	filter := []string{contracts.AgentSubject(contracts.NoProject, sessionID)}
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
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
		{"a filter write", func(ctx context.Context) error { return consumers.UpdateFilter(ctx, sessionID, filter) }},
		{"a consumer list", func(ctx context.Context) error { _, err := consumers.ListSessionConsumers(ctx); return err }},
		{"a pull", func(ctx context.Context) error {
			pull, err := consumers.Pull(ctx, sessionID, start.Name)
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
		// A give-up leaves the hold's release to the row's cleanup, which runs before the
		// consumers' close.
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
	// nats.go's own status, which Reconnected waits for: so the read-again below cannot stand in for
	// a Reconnected that reported the connection back too early.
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
