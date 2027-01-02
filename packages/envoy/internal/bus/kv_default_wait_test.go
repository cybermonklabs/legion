//go:build testhooks

package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestABucketWriteWithNoDeadlineThatIsNeverAnsweredEndsAtTheClientsRequestWait(t *testing.T) {
	t.Parallel()
	const key = "ses_write_never_answered"
	for _, row := range []struct {
		name    string
		options []bus.ConnectOption
		wait    time.Duration
	}{
		{name: "default", wait: bus.RequestTimeout},
		{name: "short request wait", options: []bus.ConnectOption{bus.WithRequestWait(500 * time.Millisecond)}, wait: 500 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, relay := sessionBucketThroughRelay(t, key, row.options...)
			kv, err := bus.OpenKeyValue(t.Context(), client.Conn, client.JS(), bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket on the client: %v", err)
			}
			if got := kv.Streams().Options().DefaultTimeout; got != row.wait {
				t.Fatalf("the bucket's JetStream timeout is %s, want %s", got, row.wait)
			}
			if len(row.options) == 0 {
				return
			}
			relay.Arm(1)
			_, err = kv.PutWithin(context.Background(), key, []byte("{}"))
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
				t.Fatalf("an unanswered write returned %v, want its deadline error", err)
			}
			if got := relay.Sent(); got != 1 {
				t.Fatalf("the relay received %d writes, want the one it dropped", got)
			}
		})
	}
}

func sessionBucketThroughRelay(t *testing.T, key string, options ...bus.ConnectOption) (*bus.Client, *testnats.UnansweredRelay) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+key)
	client, err := bus.Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := bus.EnsureKeyValue(t.Context(), bustest.Fixture(client.Conn), client.JS(), &nats.KeyValueConfig{Bucket: bus.SessionBucket}); err != nil {
		t.Fatalf("make the session bucket: %v", err)
	}
	return client, relay
}
