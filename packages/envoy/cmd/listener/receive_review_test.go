package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type firstReleaseFails struct {
	jetstream.KeyValue
	failed atomic.Bool
}

func (k *firstReleaseFails) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if record, err := decodeLeaseRecord(value); err == nil && record.Released && k.failed.CompareAndSwap(false, true) {
		return 0, natsgo.ErrTimeout
	}
	return k.KeyValue.Update(ctx, key, value, last)
}

func TestACompletedDrainClearsSubscriptionEvidenceDespiteAnUnansweredReadOrLateRelease(t *testing.T) {
	for _, fault := range []string{"the durable read uses its budget", "the first release fails"} {
		t.Run(fault, func(t *testing.T) {
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			handle, _ := recordingHandler()
			rig := newReceiverRigVia(t, hold.URL(), uri, "drain-review", "stopping", handle, testReceiveTiming(), patientLeaseTiming())
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(t.Context(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			rig.awaitRecord(t, "subscribed before stop", func(record leaseRecord) bool { return record.Subscribed })
			var held *testnats.HeldReplies
			var release *firstReleaseFails
			if fault == "the durable read uses its budget" {
				held = hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer)
			} else {
				kv := rig.lease.bucket()
				release = &firstReleaseFails{KeyValue: kv.WatchHandle()}
				rig.lease.mu.Lock()
				rig.lease.kv = bus.NewKeyValue(kv.Legacy(), release, kv.Streams())
				rig.lease.mu.Unlock()
			}
			started := time.Now()
			stopReceiver(rig)
			if elapsed := time.Since(started); elapsed >= stopHTTPGrace {
				t.Fatalf("stop took %s, want less than %s", elapsed, stopHTTPGrace)
			}
			if held != nil {
				testwait.Receive(t, "the post-drain durable read to be left unanswered", held.Withheld())
			}
			if release != nil && !release.failed.Load() {
				t.Fatal("control: no release failed")
			}
			entry, err := rig.lease.bucket().Get(rig.lease.key)
			if err != nil {
				t.Fatalf("read the stopped pod's lease: %v", err)
			}
			record, err := decodeLeaseRecord(entry.Value())
			if err != nil {
				t.Fatalf("decode the stopped pod's lease: %v", err)
			}
			if !record.Released || record.Subscribed {
				t.Fatalf("a completed drain left this pod subscribed in the released record: %+v", record.leaseFields)
			}
			hold.Release()
		})
	}
}

func TestAnUnboundReceivableReadMakesARetryWaitForANewOldBuildBinding(t *testing.T) {
	const machineID = "second-unbound-read"
	const subject = "refused.review.delivery"
	seed, public := testnats.User(t)
	grant := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>", "$KV.>"}},
	}}
	server := testnats.StartGranted(t, grant)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the old build's JetStream: %v", err)
	}
	handle, received := recordingHandler()
	rig := newReceiverRigAs(t, server.URL(), server.URL(), seed, machineID, "next", handle, testReceiveTiming(), patientLeaseTiming())
	rig.lease.now = clocktest.New(time.Now()).Now
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: rig.consumer, DeliverSubject: subject, FilterSubject: consumerFilterAll,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: consumerAckWait, MaxAckPending: consumerMaxAckPending,
		MaxDeliver: consumerMaxDeliver, InactiveThreshold: consumerInactiveThreshold,
	}); err != nil {
		t.Fatalf("create the old build's durable: %v", err)
	}
	bind := func() *natsgo.Subscription {
		t.Helper()
		sub, err := admin.Subscribe(subject, func(msg *natsgo.Msg) { _ = msg.Ack() })
		if err != nil {
			t.Fatalf("bind the old build: %v", err)
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the old build's binding: %v", err)
		}
		awaitPushBound(t, rig.client, rig.consumer, true, "the old build's binding")
		return sub
	}
	old := bind()
	putLeaseRecord(t, server.AdminURL, machineID, `{"holder":"former","boot":"former","acquisition_id":"former","released":true,"subscribed":true}`)
	refused := newPausedLine(t, rig.logs, fmt.Sprintf(`"msg":%q`, durableGrantRefusedLine))
	beside := newPausedLine(t, refused, `"msg":"durable still push-bound by an earlier lease holder; receiving beside it"`)
	rig.receiver.logger = logging.NewWithWriter(machineID, beside)
	rig.lease.Start(t.Context(), nil)
	rig.receiver.Start(nil)
	testwait.Receive(t, "the first preparation to find the earlier binding", beside.reached)
	if err := old.Unsubscribe(); err != nil {
		t.Fatalf("end the earlier binding: %v", err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the earlier unsubscribe: %v", err)
	}
	awaitPushBound(t, rig.client, rig.consumer, false, "the durable to be unbound for its second preparation")
	beside.letGo()
	testwait.Receive(t, "the subscription after the unbound second read to be refused", refused.reached)
	old = bind()
	refused.letGo()
	waitFor(t, "the retry to wait on the new binding or repeat its refused subscription", func() bool {
		return rig.receiver.report().State == receiveAwaitingBinding || strings.Count(rig.logs.String(), durableGrantRefusedLine) >= 2
	})
	if report := rig.receiver.report(); report.State != receiveAwaitingBinding || report.Lease.StaleBinding {
		t.Fatalf("the unbound second read left permission to receive beside the old build: %+v", report)
	}
	publishDurable(t, rig.client, "only for the old build")
	noneReceived(t, received, 200*time.Millisecond, "the waiting new build")
	if err := old.Unsubscribe(); err != nil {
		t.Fatalf("end the old build's new binding: %v", err)
	}
	grant.Grant.Subscribe.Allow = []string{">"}
	server.Regrant(t, grant)
	rig.awaitState(t, receiveActive, 10*time.Second)
	publishDurable(t, rig.client, "after the old build")
	if got := awaitReceived(t, received, 10*time.Second, "delivery after the old build ends"); got.data != "after the old build" {
		t.Fatalf("the new build received %q, want the post-binding message", got.data)
	}
}
