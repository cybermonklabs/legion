//go:build unix

package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

func startOwnLease(t *testing.T, urls []string, instance string, logs *lockedBuffer) *lease {
	t.Helper()
	l, _ := openDeliveryLease(t.Context(), urls, 1, leaseTestMachine, instance, logging.NewWithWriter(leaseTestMachine, logs), newNATSStart(listenerCredentialWait))
	if l == nil {
		t.Fatalf("the delivery lease did not open:\n%s", logs.String())
	}
	t.Cleanup(func() { l.bucket().Streams().Conn().Close() })
	l.Start(t.Context(), nil)
	awaitLeaseLogged(t, instance+" to hold the lease", 10*time.Second, logs, l.Holding)
	return l
}

func awaitLeaseLogged(t *testing.T, what string, within time.Duration, logs *lockedBuffer, cond func() bool) {
	t.Helper()
	if !testwait.Holds(within, testwait.Poll, cond) {
		t.Fatalf("%s: not within %s; the lease logged:\n%s", what, within, logs.String())
	}
}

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

// A link that is back 2 s after its loss costs the holder neither limit of its term. Its receive
// connection is back within leaseReceiveLost. Its lease's connection is back before the last retry
// inside the validity, even where the loss came a whole renewal interval after the last renewal.
func TestALinkBackAfterTwoSecondsEndsNoTerm(t *testing.T) {
	t.Parallel()
	const lost, connect = 2 * time.Second, 150 * time.Millisecond
	var short, longest time.Duration
	for pass := 1; pass <= listenerShortRedials; pass++ {
		short += listenerRedialWait(pass, natsconn.PromptRedialWait(pass, func(int64) int64 { return 0 }))
		longest = max(longest, listenerRedialWait(pass, natsconn.PromptRedialWait(pass, func(n int64) int64 { return n - 1 })))
	}
	back := lost + longest + connect
	if short <= lost {
		t.Errorf("the short waits of an outage can end after %s, want them to last past a loss of %s", short, lost)
	}
	if back >= leaseReceiveLost {
		t.Errorf("a connection lost for %s is back after up to %s, want under leaseReceiveLost, %s", lost, back, leaseReceiveLost)
	}
	if renewed, validity := leaseRenewEvery+back+leaseRetryEvery, leaseTTL-leaseMargin; renewed >= validity {
		t.Errorf("a lease whose connection was lost for %s is renewed up to %s after its last renewal, want under its validity, %s", lost, renewed, validity)
	}
}

// The delivery lease rides a NATS connection of its own (openDeliveryLease). A link that goes
// silent - its packets dropped and no socket closed - leaves a connection on nats.go's default
// pings reading connected for four to six minutes, while every renewal of the lease times out, its
// holder drops every message it receives, and no pod of the machine delivers. The lease's
// connection detects a silent cut as every other connection of the listener does
// (bus.WithSilentCutDetection): it declares the link stale two to three seconds in and reconnects,
// and the holder renews its record again within seconds. The renewal that waits on the silent link
// ends with that connection, not with the lease's validity, so a link that goes silent right after
// a renewal ends no term. Only the lease's own link is stalled here (testnats.StallRelay), so the
// row measures the lease connection's detection alone. A renewal sent just before the stall may
// still land, so the row waits for two renewals past the record it read.
func TestALeaseWhoseOwnLinkGoesSilentRenewsItsRecordAgainWithinSeconds(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := testnats.StartStallRelay(t, uri)
	var logs lockedBuffer
	l := startOwnLease(t, []string{relay.URL()}, "pod-silent", &logs)
	kv := watchListenerState(t, uri)
	valid := l.Status().ValidUntil
	awaitLeaseLogged(t, "pod-silent to hear of its next renewal", 5*time.Second, &logs, func() bool {
		return l.Status().ValidUntil.After(valid)
	})
	_, before := readLease(t, kv)

	relay.Stall()
	awaitLeaseLogged(t, "pod-silent's record renewed twice past its silent link", 10*time.Second, &logs, func() bool {
		record, entry := readLease(t, kv)
		return record.Holder == "pod-silent" && !record.Released && entry.Revision() >= before.Revision()+2
	})
	if strings.Contains(logs.String(), "listener lease lapsed") {
		t.Fatalf("the lease lapsed though its link went silent right after a renewal; the lease logged:\n%s", logs.String())
	}
	awaitLeaseLogged(t, "pod-silent to hold the lease again", 5*time.Second, &logs, l.Holding)
}

// A connection that goes silent keeps the durable's deliver subject subscribed until the server's
// pings end it, minutes later on a hub with default pings, and the server spends one delivery of
// each message on it per ack wait. The row shortens the ack wait while the link is silent, so the
// message spends more deliveries there in a moment than the 200 that older builds set as the
// server's limit (spent), and more than the handler's own. No unsubscribe of
// the lost pod may reach the server: its lease clock is held, so its term does not lapse before the
// stall, and it sends other bytes right after it, since the relay still passes on the first ones.
func TestAMessageOutlivesADeadConnectionThatSpentMoreThanTwoHundredDeliveries(t *testing.T) {
	t.Parallel()
	const machineID, spent = "box-dead-connection", 200
	uri := testnats.URL(t)
	relay := testnats.StartStallRelay(t, uri)
	lost := startReceiverRigOnHeldLeaseClock(t, relay.URL(), machineID, "pod-lost", func(_ context.Context, msg *natsgo.Msg) {
		t.Errorf("the lost pod handled %q behind its silent link", msg.Data)
	}, testReceiveTiming(), testLeaseTiming())
	lost.awaitState(t, receiveActive, 10*time.Second)
	t.Cleanup(func() {
		lost.lease.bucket().Conn().Close()
		lost.client.Connection().Close()
	})
	owner := connectStreamOwner(t, uri)
	durable, err := owner.JS().ConsumerInfo(bus.Stream, lost.consumer)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	update := func(config natsgo.ConsumerConfig) {
		t.Helper()
		if _, err := owner.JS().UpdateConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("update the durable: %v", err)
		}
	}

	relay.Stall()
	if err := lost.client.Connection().Publish("example.last-bytes", nil); err != nil {
		t.Fatalf("send the lost pod's last bytes: %v", err)
	}
	relay.AwaitParked(t)
	quick := durable.Config
	quick.AckWait = 20 * time.Millisecond
	update(quick)
	sequence := publishDurable(t, owner, "sent to the dead connection")
	testwait.Until(t, fmt.Sprintf("the server to spend more than %d deliveries on the dead connection", spent), func() (string, bool) {
		info, err := owner.JS().ConsumerInfo(bus.Stream, lost.consumer)
		if err != nil {
			return fmt.Sprintf("read the durable: %v", err), false
		}
		return fmt.Sprintf("push-bound %v, %d deliveries, %d pending ack", info.PushBound, info.Delivered.Consumer, info.NumAckPending),
			info.PushBound && info.Delivered.Consumer > spent
	})
	update(durable.Config)

	handle, received := recordingHandler()
	startReceiverRigTakingAnExpiredRecord(t, uri, machineID, "pod-next", handle, testReceiveTiming(), testLeaseTiming())
	message := awaitReceived(t, received, 2*consumerAckWait, "the next pod")
	if message.data != "sent to the dead connection" || message.delivered <= spent {
		t.Fatalf("the next pod received %q at delivery %d, want the message past its delivery %d", message.data, message.delivered, spent)
	}
	awaitDurableState(t, owner, lost.consumer, 0, sequence)
	if again := len(received); again != 0 {
		t.Fatalf("the next pod received the message %d more times", again)
	}
}

// A connection that closes for good, as nats.go closes one on a server error that it does not know,
// leaves the lease's bucket handle on a connection that answers every call with
// nats.ErrConnectionClosed. The lease dials its connection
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

// The machine's shared delivery ledger is on the lease's bucket (leaseLedger), and the durable lane
// waits for the ledger's connection before it asks the ledger again after a failed call
// (ledgerConnected). A lease whose connection closes for good dials it again and opens the bucket
// on the new one (newLease's reopen), so the ledger and that wait follow the handle the lease holds
// now (lease.bucket). A ledger kept on the handle of the closed connection would fail every
// attempt with nats.ErrConnectionClosed, and a wait kept on that connection would read it down for
// good, so the lane would NAK every message it took for as long as the pod ran. The row closes the
// lease's connection as nats.go would, waits for the bucket reopened on another, and asks both.
func TestTheLedgerOfALeaseWhoseConnectionClosesAttemptsOnTheConnectionItDialledAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	var logs lockedBuffer
	l := startOwnLease(t, []string{uri}, "pod-ledger", &logs)
	ledger := leaseLedger(l, leaseTestMachine, time.Second)
	reconnected := ledgerConnected(func() *lease { return l })
	const sessionID = "ses_ledger_redial"
	if attempt, err := ledger.Attempt("before-the-close", sessionID); err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("the ledger's attempt before the close = %+v (%v), want to proceed", attempt, err)
	}
	closed := l.bucket().Conn()

	closed.Close()
	awaitLeaseLogged(t, "pod-ledger's bucket opened again on a connection it dialled again", 15*time.Second, &logs, func() bool {
		return l.bucket().Conn() != closed
	})
	if !reconnected(t.Context()) {
		t.Fatalf("the ledger's reconnect wait read no connection within %s once the lease dialled its connection again", ledgerReconnectWait)
	}
	if attempt, err := ledger.Attempt("after-the-close", sessionID); err != nil || attempt.Verdict != dedupe.Proceed {
		t.Fatalf("the ledger's attempt after the lease dialled its connection again = %+v (%v), want to proceed", attempt, err)
	}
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

func reopening(l *lease) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reopening
}

type electingKV struct {
	natsgo.KeyValue
	electing atomic.Bool
}

func (k *electingKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if k.electing.Load() {
		return nil, natsgo.ErrNoResponders
	}
	return k.KeyValue.Get(key)
}

// A read answered with no responders, and a write with no stream, mean that the bucket's stream is
// gone, or that it is electing a leader, as a member's restart or a lost leader makes it. Only a
// gone stream needs the bucket opened again, so the lease reads the stream before it reopens: while
// the stream stands nothing is opened again and no reopen is logged, and the lease's calls go on
// through the handle it holds. Once the stream is deleted, the same answers have it open the bucket
// again. Before, every such answer started a reopen, so an election logged a reopen of a bucket
// that was never lost.
func TestALeaseWhoseBucketAnswersNoResponderWhileItsStreamStandsDoesNotOpenItAgain(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	electing := &electingKV{KeyValue: kv.Legacy()}
	electing.electing.Store(true)
	var logs lockedBuffer
	var reopens atomic.Int32
	l := newLease(boundedLegacyLeaseKV(kv, electing), leaseTestMachine, "pod-electing", productionLeaseConfig(), time.Now, logging.NewWithWriter(leaseTestMachine, &logs), func(context.Context) (bus.KeyValue, error) {
		reopens.Add(1)
		return kv, nil
	})
	l.Start(t.Context(), nil)
	t.Cleanup(func() { _ = l.Release(context.Background()) })

	awaitLeaseLogged(t, "pod-electing to note its failed read", 5*time.Second, &logs, func() bool {
		return strings.Contains(logs.String(), "listener lease state unavailable")
	})
	awaitLeaseLogged(t, "the read of the bucket's stream to end", 5*time.Second, &logs, func() bool { return !reopening(l) })
	if n := reopens.Load(); n != 0 || strings.Contains(logs.String(), "listener lease bucket reopen") {
		t.Fatalf("the bucket was opened again %d times while its stream stood; the lease logged:\n%s", n, logs.String())
	}

	dropListenerState(t, kv)
	awaitLeaseLogged(t, "pod-electing to open its bucket again once its stream is gone", 10*time.Second, &logs, func() bool {
		return reopens.Load() > 0
	})
}

// A reopen dials the lease's closed connection again under the lease's run (newLease's reopen,
// dialLease), so a Release ends a redial that is still trying, and the reopen logs no failed try
// for it. Here the server is down, so each try of the redial is refused. Before, the redial ran with
// no context: bus.Dial's ten tries, a second apart and up to five seconds each, ran on for as long
// as a minute past the Release, and a server back inside them got a connection nothing used or
// closed.
func TestAReleaseEndsTheRedialOfItsLeasesClosedConnection(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	var logs lockedBuffer
	l := startOwnLease(t, []string{uri}, "pod-released", &logs)
	server.Stop(t)
	l.bucket().Streams().Conn().Close()
	awaitLeaseLogged(t, "pod-released to dial its closed connection again", 10*time.Second, &logs, func() bool { return reopening(l) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = l.Release(ctx)
	awaitLeaseLogged(t, "the redial to end with the release", 2*time.Second, &logs, func() bool { return !reopening(l) })
	if tries := linesIn(logs.String(), leaseBucketReopenFailedLine, map[string]any{}); len(tries) != 0 {
		t.Fatalf("the reopen logged %v for a try the release ended:\n%s", tries, logs.String())
	}
}
