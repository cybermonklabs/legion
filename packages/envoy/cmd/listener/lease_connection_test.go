//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// startOwnLease opens the delivery lease as main opens it (openDeliveryLease), on urls, for pod
// instance, starts it, and waits until it holds the lease. Its log goes to logs.
func startOwnLease(t *testing.T, urls []string, instance string, logs *lockedBuffer) *lease {
	t.Helper()
	l := openDeliveryLease(t.Context(), urls, 1, leaseTestMachine, instance, logging.NewWithWriter(leaseTestMachine, logs), newNATSStart(listenerCredentialWait))
	if l == nil {
		t.Fatalf("the delivery lease did not open:\n%s", logs.String())
	}
	t.Cleanup(func() { l.bucket().Streams().Conn().Close() })
	l.Start(t.Context())
	awaitLeaseLogged(t, instance+" to hold the lease", 10*time.Second, logs, l.Holding)
	return l
}

// awaitLeaseLogged is awaitLease, naming the lease's log when the wait fails.
func awaitLeaseLogged(t *testing.T, what string, within time.Duration, logs *lockedBuffer, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s; the lease logged:\n%s", what, within, logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// watchListenerState opens the listener state bucket on a connection of the test's own to uri, so
// the test reads the lease record past whatever it does to the lease's own link.
func watchListenerState(t *testing.T, uri string) bus.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket beside the lease: %v", err)
	}
	return kv
}

// The delivery lease rides a NATS connection of its own (openDeliveryLease). A link that goes
// silent - its packets dropped and no socket closed - leaves a connection on nats.go's default
// pings reading connected for four to six minutes, while every renewal of the lease times out, its
// holder drops every message it receives, and no pod of the machine delivers. The lease's
// connection detects a silent cut as every other connection of the listener does
// (bus.WithSilentCutDetection): it declares the link stale two to three seconds in and reconnects,
// and the holder renews its record again within seconds. Only the lease's own link is stalled here
// (testnats.StallRelay), so the row measures the lease connection's detection alone. A renewal sent
// just before the stall may still land, so the row waits for two renewals past the record it read.
func TestALeaseWhoseOwnLinkGoesSilentRenewsItsRecordAgainWithinSeconds(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := testnats.StartStallRelay(t, uri)
	var logs lockedBuffer
	l := startOwnLease(t, []string{relay.URL()}, "pod-silent", &logs)
	kv := watchListenerState(t, uri)
	_, before := readLease(t, kv)

	relay.Stall()
	awaitLeaseLogged(t, "pod-silent's record renewed twice past its silent link", 10*time.Second, &logs, func() bool {
		record, entry := readLease(t, kv)
		return record.Holder == "pod-silent" && !record.Released && entry.Revision() >= before.Revision()+2
	})
	awaitLeaseLogged(t, "pod-silent to hold the lease again", 5*time.Second, &logs, l.Holding)
}

// A connection that closes for good - an nkey refused twice in a row, which nats.go answers by
// closing the connection, or any other close nats.go makes - leaves the lease's bucket handle on a
// connection that answers every call with nats.ErrConnectionClosed. The lease dials its connection
// again and reopens the bucket on it, so the pod holds the lease again: without that it never
// renews its record again while /livez and /healthz say it is well. The row closes the lease's
// connection as nats.go would, and reads the record renewed again through a handle on another
// connection. A redial inside the holder's validity keeps the hold, so the row asks for no lapse.
func TestALeaseWhoseConnectionClosesHoldsTheLeaseAgainAfterItsRedial(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	var logs lockedBuffer
	l := startOwnLease(t, []string{uri}, "pod-closed", &logs)
	kv := watchListenerState(t, uri)
	closed := l.bucket().Streams().Conn()
	_, before := readLease(t, kv)

	closed.Close()
	awaitLeaseLogged(t, "pod-closed's record renewed again on a connection it dialled again", 15*time.Second, &logs, func() bool {
		record, entry := readLease(t, kv)
		return l.Holding() && l.bucket().Streams().Conn() != closed &&
			record.Holder == "pod-closed" && !record.Released && entry.Revision() >= before.Revision()+2
	})
}

// A listener state bucket deleted while the pods run - an operator's delete, or a stream lost with
// its server's store - answers each read with no responders and each write with no stream. The
// lease opens the bucket again, which creates it as the start does (openListenerState), and the pod
// holds the lease again on it: without that no pod of the machine holds the lease again until one
// restarts, and each stays 200 standby on /healthz meanwhile. The bucket made again starts empty,
// so a record read on it at all is one the lease wrote after the delete.
func TestALeaseWhoseBucketIsDeletedOpensItAgainAndHoldsTheLease(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	var logs lockedBuffer
	l := startOwnLease(t, []string{uri}, "pod-deleted", &logs)
	kv := watchListenerState(t, uri)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream beside the lease: %v", err)
	}

	if err := js.DeleteStream("KV_" + bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the listener state bucket: %v", err)
	}
	awaitLeaseLogged(t, "pod-deleted's record written again on the bucket opened again", 15*time.Second, &logs, func() bool {
		entry, err := kv.Get(leaseTestKey)
		if err != nil {
			return false
		}
		record, err := decodeLeaseRecord(entry.Value())
		return err == nil && l.Holding() && record.Holder == "pod-deleted" && !record.Released
	})
}
