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
// of the client that owns the handle's connection, as the stores' own docs say, rather than the
// jetstream package's own default of 5 s: the write goes through the bucket's jetstream handle
// (bus.KeyValue.PutWithin, which the session registry's PutWithin makes), and the bus opens that
// handle with the client's request wait as its default timeout. The client's request wait here is
// the time left to the test's give-up (bustest.AnsweredWait), so the write's own deadline is there;
// the row below reads the production wait, RequestTimeout, on a client that sets none. The relay
// holds the write's publish to the session's key and passes it on 7 s after the relay has seen it,
// past the jetstream package's 5 s however late the send began, so the hub answers it then. The
// hold is the row's subject, a hub slower than 5 s, and a loaded machine only lengthens it: no span
// of the row ends the write before the give-up.
//
// The control is the handle opened with the jetstream package's defaults: the write ends at 5 s
// with context deadline exceeded, and the row fails at its read of the answer.
func TestABucketWriteWithNoDeadlineWaitsTheClientsRequestWait(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_write_answered_late"
	sessions, _, relay := sessionRegistryThroughRelay(t, sessionID, bus.WithRequestWait(bustest.AnsweredWait(t)))
	release := make(chan struct{})
	relay.HoldNext(release)
	answered := make(chan error, 1)
	go func() {
		_, _, err := sessions.PutWithin(context.Background(), sessionID, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + sessionID}, nil)
		answered <- err
	}()
	testwait.Until(t, "the relay to see the write's send and hold it", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	held := time.Now()
	time.AfterFunc(7*time.Second, func() { close(release) })
	if err := testwait.Receive(t, "the write's answer", answered); err != nil {
		t.Fatalf("a registration write the hub answered 7 s after the relay held it returned %v after %s, want it stored: a write with no deadline waits the client's request wait, not the jetstream package's 5 s", err, time.Since(held).Round(100*time.Millisecond))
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
	_, _, err = sessions.PutWithin(context.Background(), sessionID, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + sessionID}, nil)
	took := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("a registration write the hub never answered returned %v after %s, want it ended by its deadline", err, took.Round(100*time.Millisecond))
	}
	if took < bus.RequestTimeout {
		t.Fatalf("a registration write the hub never answered ended after %s, want no sooner than the client's request wait (%s)", took.Round(100*time.Millisecond), bus.RequestTimeout)
	}
}

// sessionRegistryThroughRelay is a session registry on its production defaults over a client that
// keeps the bus's own request wait, which the rows read, unless options set another, with its start
// deadline and the bound of the bucket reads the bus bounds itself at the test's give-up, and the
// client itself, whose connection reaches the hub through a relay that counts, holds and drops the
// client's sends on sessionID's key.
func sessionRegistryThroughRelay(t *testing.T, sessionID string, options ...bus.ConnectOption) (*session.SessionRegistry, *bus.Client, *testnats.UnansweredRelay) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+sessionID)
	options = append([]bus.ConnectOption{bus.StartDeadline(t)}, options...)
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
