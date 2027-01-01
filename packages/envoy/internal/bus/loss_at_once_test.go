//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASessionConsumerCallWhileTheConnectionIsDownAnswersAtOnce(t *testing.T) {
	t.Parallel()
	lossAtOnceRow(t, "ses_loss_at_once", false)
}

func TestASessionConsumerCallWhileTheConnectionIsClosedAnswersAtOnce(t *testing.T) {
	t.Parallel()
	lossAtOnceRow(t, "ses_loss_at_once_closed", true)
}

func lossAtOnceRow(t *testing.T, sessionID string, closeIt bool) {
	t.Helper()
	url := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{url}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	proxy := testnats.StartProxy(t, url)
	consumers, err := ConnectSessionConsumers([]string{proxy.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect the session consumers through the proxy: %v", err)
	}
	t.Cleanup(consumers.Close)
	filter := []string{contracts.AgentSubject(contracts.NoProject, sessionID)}
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, sessionID, filter, 0)
		return err
	}); err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}

	down := consumers.client.Connection()
	proxy.Cut()
	testwait.Until(t, "the session consumers' client to read its connection down once the proxy was cut (the last read is whether it still read connected)", func() (bool, bool) {
		connected := consumers.client.Connected()
		return connected, !connected
	})
	if closeIt {
		consumers.CloseConnection()
		if !down.IsClosed() {
			t.Fatal("the client's connection is not closed after CloseConnection")
		}
	}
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
		callCtx, cancel := context.WithTimeout(context.Background(), ownWait(t))
		started := time.Now()
		err := call.call(callCtx)
		took := time.Since(started)
		fired := callCtx.Err() != nil
		cancel()
		var answered *connectionLost
		atOnce := errors.As(err, &answered) && answered.unsent && answered.cause == nil
		if !errors.Is(err, ErrRequestLostWithConnection) || !atOnce || fired || consumers.client.Connected() {
			t.Fatalf("%s made while the connection was down (closed: %t) answered %v after %s (its own deadline fired: %t), want ErrRequestLostWithConnection at once, unsent and before any dial, while that deadline ran and the connection was down", call.name, closeIt, err, took, fired)
		}
		t.Logf("%s made while the connection was down (closed: %t) answered %s: %v", call.name, closeIt, took, err)
		lost = err
	}
	if closeIt && consumers.client.Connection() != down {
		t.Fatal("the client replaced its closed connection while the proxy refused every dial")
	}

	proxy.Restore()
	if !Reconnected(ctx, lost) {
		t.Fatal("Reconnected did not report the connection back once the proxy was restored")
	}
	if !natsReadsConnected(consumers.client) {
		t.Fatal("Reconnected reported the connection back and the client is not connected")
	}
	if closeIt && consumers.client.Connection() == down {
		t.Fatal("Reconnected reported the connection back on the closed connection, with no replacement dialled")
	}
	var id string
	err = madeAgainOnceBack(ctx, func() (err error) {
		id, err = consumers.StreamID(ctx)
		return err
	})
	if err != nil || id == "" {
		t.Fatalf("the stream read made once the connection was back answered %q, %v", id, err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Delete(ctx, sessionID, nil)
		return err
	}); err != nil {
		t.Fatalf("the delete made once the connection was back answered %v", err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, sessionID)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the delete made once the connection was back = %v, want ErrSessionConsumerNotFound", err)
	}
}
