package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASecondProbeOfABucketIsNotHeldWhileTheKeepersReadWaitsForTheConnection(t *testing.T) {
	t.Parallel()
	bucket := CopiedBuckets()[0]
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO.KV_"+bucket)
	proxy := testnats.StartProxy(t, relay.URL())
	t.Cleanup(proxy.Restore)
	client, err := Connect([]string{proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	keeping, stop := context.WithCancel(context.WithValue(testwait.Context(t), firstReadLimitKey{}, time.Hour))
	kept := make(chan struct{})
	returned := make(chan struct{}, 1)
	t.Cleanup(func() {
		stop()
		proxy.Restore()
		testwait.Receive(t, "the keeper's pass to end", kept)
	})
	relay.Arm(1)
	go func() {
		defer close(kept)
		client.keepBuckets(keeping, client.JS(), []string{bucket}, 3)
		returned <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the relay to count a send of "+relay.Subject(), "the keeper's pass", returned, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	waits := client.reconnectWaits.Load()
	proxy.Cut()
	testwait.Until(t, "the keeper to wait for the connection its read lost (reconnectWaits)", func() (uint64, bool) {
		now := client.reconnectWaits.Load()
		return now, now > waits
	})

	ctx := testwait.Context(t)
	probe := runHeld(func() error {
		_, err := ProbeCopiedBucket(ctx, client.JS(), bucket, func() (*nats.StreamInfo, error) {
			return client.JS().StreamInfo("KV_"+bucket, nats.Context(ctx))
		})
		return err
	})
	err = testwait.Receive(t, "a second probe of the bucket while the cut refuses every reconnect", probe)
	if !errors.Is(err, ErrReconnecting) && !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the second probe of %s answered %v while the cut refused every reconnect, want its read refused or lost with the connection", bucket, err)
	}
	proxy.Restore()
	testwait.Until(t, "the keeper to read the bucket again once the connection was back (keepBuckets)", func() (int, bool) {
		return relay.Sent(), relay.Sent() >= 2
	})
}

func slotTaken(t *testing.T, client *Client, bucket string) (taken <-chan struct{}, answer <-chan error) {
	ran := make(chan struct{})
	return ran, runHeld(func() error {
		_, err := ProbeCopiedBucket(testwait.Context(t), client.JS(), bucket, func() (*nats.StreamInfo, error) {
			close(ran)
			return nil, nil
		})
		return err
	})
}

func requireRaisedOnceBack(t *testing.T, logs *capturedLogs, returned <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the keeper's pass once the connection was back", returned)
	lines := logs.recordsWithMsg(t, keeperRaiseFailedMsg)
	if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), ReplicasEnvVar+"=2") {
		t.Fatalf("the keeper logged %v, want one %q line naming the server's refusal of the raise (%s=2), made once the connection was back", lines, keeperRaiseFailedMsg, ReplicasEnvVar)
	}
}

func TestAKeepersBucketReadSentAgainIntoAnOutageLetsItsProbeSlotGoAndIsMadeAgainOnceBack(t *testing.T) {
	t.Parallel()
	bucket := CopiedBuckets()[0]
	logs := captureLogs()
	var dropAt atomic.Pointer[func()]
	client, hold, gate := redialGatedClient(t, WithLogger(logs.logger), clientOption(func(o *connectOpts) {
		o.beforeRequestSend = func() {
			if drop := dropAt.Swap(nil); drop != nil {
				(*drop)()
			}
		}
	}))
	if _, err := CreateMissingCopiedBucket(testwait.Context(t), client.Conn, client.JS(), bucket, 1); err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	conn := client.Connection()
	reads := clocktest.New(time.Now())
	keeping := withReadLimit(withWaitClock(testwait.Context(t), reads))
	held := hold.Hold(bucketOpenSubject(bucket))
	returned := make(chan struct{}, 1)
	go func() {
		client.keepBuckets(keeping, client.JS(), []string{bucket}, 2)
		returned <- struct{}{}
	}()
	awaitWithheldBefore(t, held, "the keeper's pass", returned)
	drop := func() { dropAtGate(hold, gate, conn) }
	dropAt.Store(&drop)
	limit := reads.Now().Add(firstReadLimit)
	reads.AwaitArmedAt(t, "the limit of the keeper's first read", limit)
	waits := client.reconnectWaits.Load()
	reads.Set(limit)
	slotWait := limit.Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the keeper to wait for the connection outside the probe slot (reconnectWaits)", "the keeper's pass", returned, func() (uint64, bool) {
		if slices.ContainsFunc(reads.Armed(), slotWait.Equal) {
			t.Fatal("the keeper's read refused while NATS reconnects waited for the connection inside its probe slot: awaitReconnect armed its cap on the read clock")
		}
		now := client.reconnectWaits.Load()
		return now, now > waits
	})
	if dropAt.Load() != nil {
		t.Fatal("the keeper waited for the connection though no send of its met the drop")
	}
	taken, probe := slotTaken(t, client, bucket)
	testwait.Receive(t, "a second probe of the bucket to take its probe slot while the gate holds the reconnect", taken)
	if err := testwait.Receive(t, "the second probe's answer", probe); err != nil {
		t.Fatalf("the second probe of %s answered %v", bucket, err)
	}
	if len(returned) > 0 {
		t.Fatal("the keeper's pass ended while the gate held the reconnect, want it waiting for the connection to read the bucket again")
	}
	gate.open()
	requireRaisedOnceBack(t, logs, returned)
}

func TestAKeepersBucketReadDuringAHeldReconnectHandshakeLetsItsProbeSlotGo(t *testing.T) {
	t.Parallel()
	bucket := CopiedBuckets()[0]
	logs := captureLogs()
	client, hold := heldHandshakeClient(t, answered(t, WithReplicas(1), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithLogger(logs.logger))...)
	if _, err := CreateMissingCopiedBucket(testwait.Context(t), client.Conn, client.JS(), bucket, 1); err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	conn := client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	reads := clocktest.New(time.Now())
	keeping := withReadLimit(withWaitClock(testwait.Context(t), reads))
	returned := make(chan struct{}, 1)
	go func() {
		client.keepBuckets(keeping, client.JS(), []string{bucket}, 2)
		returned <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the keeper's read to arm its limit in the probe slot", "the keeper's pass", returned, func() (int, bool) {
		arms := reads.Arms()
		return arms, arms > 0
	})
	taken, probe := slotTaken(t, client, bucket)
	testwait.Receive(t, "a second probe of the bucket to take its probe slot while the reconnect's handshake is held", taken)
	testnats.RequireLockHeld(t, conn)
	if err := testwait.Receive(t, "the second probe's answer", probe); err != nil {
		t.Fatalf("the second probe of %s answered %v", bucket, err)
	}
	hold.Release()
	requireRaisedOnceBack(t, logs, returned)
}
