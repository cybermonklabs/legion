package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABucketWriteWithNoDeadlineThatIsNeverAnsweredEndsAtTheClientsRequestWait(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_write_never_answered"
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
			sessions, kv, relay := sessionRegistryThroughRelay(t, sessionID, row.options...)
			if got := kv.Streams().Options().DefaultTimeout; got != row.wait {
				t.Fatalf("the bucket's JetStream timeout is %s, want %s", got, row.wait)
			}
			if len(row.options) == 0 {
				return
			}
			relay.Arm(1)
			_, _, err := sessions.PutWithin(context.Background(), sessionID, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + sessionID}, nil)
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
				t.Fatalf("an unanswered write returned %v, want its deadline error", err)
			}
			if got := relay.Sent(); got != 1 {
				t.Fatalf("the relay received %d writes, want the one it dropped", got)
			}
		})
	}
}

type requestWaitSetup struct {
	nats.JetStreamContext
	lookup nats.JetStreamContext
}

type requestWaitBucket struct{ nats.KeyValue }

func (js requestWaitSetup) KeyValue(bucket string) (nats.KeyValue, error) {
	kv, err := js.lookup.KeyValue(bucket)
	if err != nil {
		return nil, err
	}
	return requestWaitBucket{kv}, nil
}

func sessionRegistryThroughRelay(t *testing.T, sessionID string, options ...bus.ConnectOption) (*session.SessionRegistry, bus.KeyValue, *testnats.UnansweredRelay) {
	t.Helper()
	uri := testnats.URL(t)
	ctx := testwait.Context(t)
	end := testnats.GiveUpDeadline(t)
	setup, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect the registry's setup client: %v", err)
	}
	t.Cleanup(setup.Close)
	if _, err := bus.EnsureKeyValue(ctx, bustest.Fixture(setup.Conn), setup.JS(), &nats.KeyValueConfig{
		Bucket: bus.SessionBucket, TTL: session.BucketMaxAge, Replicas: 1, Storage: nats.FileStorage,
	}); err != nil {
		t.Fatalf("provision the session bucket: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, "$KV."+bus.SessionBucket+"."+sessionID)
	options = append([]bus.ConnectOption{bus.WithStartDeadline(end), bus.WithStartHangGuardUntil(end), bus.WithBucketReadTimeoutUntil(end)}, options...)
	control, err := bus.Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the request-wait control through the relay: %v", err)
	}
	t.Cleanup(control.Close)
	lookup := requestWaitSetup{JetStreamContext: control.JS(), lookup: bustest.JetStream(t, control.Conn)}
	kv, err := bus.OpenKeyValue(ctx, control.Conn, lookup, bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket within the setup deadline: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, setup.Conn, session.WithSessionReplicas(1),
		session.WithSessionRequestWait(time.Duration(1<<60)),
		session.WithSessionBucketWrap(func(bus.KeyValue) bus.KeyValue { return kv }))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	return sessions, kv, relay
}
