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

// A bucket write made under a context with no deadline waits for its answer up to the request wait
// of the client that owns the handle's connection (RequestTimeout, 10 s, on a client that set no
// WithRequestWait), as the stores' own docs say, rather than the jetstream package's own default of
// 5 s: the write goes through the bucket's jetstream handle (bus.KeyValue.PutWithin, which the
// session registry's PutWithin makes), and the bus opens that handle with the client's request wait
// as its default timeout. The relay holds the write's publish to the session's key and passes it
// on 7 s after the write began, so the hub answers it then; the client and the session registry run
// on their production defaults. The span is the row's subject, a hub slower than 5 s and quicker
// than the wait, so it runs on the wall clock: the bound starts within the send the relay then
// holds, so the row times its hold from before that send and leaves the rest of the wait, about
// 3 s, for the relay and the hub.
//
// The control is the handle opened with the jetstream package's defaults: the write ends at 5 s
// with context deadline exceeded, and the row fails at its read of the answer.
func TestABucketWriteWithNoDeadlineWaitsTheClientsRequestWait(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_write_answered_late"
	sessions, _, relay := sessionRegistryThroughRelay(t, sessionID)
	release := make(chan struct{})
	relay.HoldNext(release)
	answered := make(chan error, 1)
	began := time.Now()
	time.AfterFunc(7*time.Second, func() { close(release) })
	go func() {
		_, err := sessions.PutWithin(context.Background(), sessionID, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + sessionID})
		answered <- err
	}()
	testwait.Until(t, "the relay to see the write's send and hold it", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	if err := testwait.Receive(t, "the write's answer", answered); err != nil {
		t.Fatalf("a registration write the hub answered 7 s after it began returned %v after %s, want it stored: a write with no deadline waits the client's request wait (%s)", err, time.Since(began).Round(100*time.Millisecond), bus.RequestTimeout)
	}
	if relay.Sent() != 1 {
		t.Fatalf("control: the relay saw %d sends of the write, want the one it held", relay.Sent())
	}
}

// A bucket write made under a context with no deadline whose answer never comes still ends: at the
// request wait of the client that owns the handle's connection (RequestTimeout, 10 s, on a client
// that set no WithRequestWait), with the deadline the bus gave it. The relay drops the write's
// publish to the session's key, so the hub never answers it. The handle a client opens carries that
// wait as its default timeout, which the row reads too, so a wait longer than the request wait
// fails it as well as a shorter one.
func TestABucketWriteWithNoDeadlineThatIsNeverAnsweredEndsAtTheClientsRequestWait(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_write_never_answered"
	sessions, client, relay := sessionRegistryThroughRelay(t, sessionID)
	kv, err := bus.OpenKeyValue(t.Context(), client.Conn, client.JS(), bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket on the client: %v", err)
	}
	if wait := kv.Streams().Options().DefaultTimeout; wait != bus.RequestTimeout {
		t.Fatalf("the bucket's jetstream handle waits %s for a call with no deadline, want the client's request wait (%s)", wait, bus.RequestTimeout)
	}
	relay.Arm(1)
	began := time.Now()
	_, err = sessions.PutWithin(context.Background(), sessionID, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + sessionID})
	took := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("a registration write the hub never answered returned %v after %s, want it ended by its deadline", err, took.Round(100*time.Millisecond))
	}
	if took < bus.RequestTimeout {
		t.Fatalf("a registration write the hub never answered ended after %s, want no sooner than the client's request wait (%s)", took.Round(100*time.Millisecond), bus.RequestTimeout)
	}
}

// sessionRegistryThroughRelay is a session registry on its production defaults over a client that
// keeps the bus's own request wait, which the rows read, with its start deadline and the bound of the
// bucket reads the bus bounds itself at the test's give-up, and the client itself, whose connection
// reaches the hub through a relay that counts, holds and drops the client's sends on sessionID's key.
func sessionRegistryThroughRelay(t *testing.T, sessionID string) (*session.SessionRegistry, *bus.Client, *testnats.UnansweredRelay) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+sessionID)
	options := []bus.ConnectOption{bus.StartDeadline(t)}
	if end, bounded := testwait.GiveUpAt(t); bounded {
		options = append(options, bus.WithBucketReadTimeout(time.Until(end)))
	}
	client, err := bus.Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	return sessions, client, relay
}
