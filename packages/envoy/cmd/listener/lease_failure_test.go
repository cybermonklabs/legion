package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

type leaseFailureBucket struct {
	jetstream.KeyValue
	failRead  atomic.Bool
	failTake  atomic.Bool
	failRenew atomic.Bool
	older     jetstream.KeyValueEntry
}

var errLeaseCallBlocked = errors.New("test: the lease call is refused")

func (k *leaseFailureBucket) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if k.failRead.Load() {
		return nil, errLeaseCallBlocked
	}
	if k.older != nil {
		return k.older, nil
	}
	return k.KeyValue.Get(ctx, key)
}

func (k *leaseFailureBucket) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if k.failTake.Load() {
		return 0, errLeaseCallBlocked
	}
	return k.KeyValue.Create(ctx, key, value, opts...)
}

func (k *leaseFailureBucket) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if k.failRenew.Load() || k.failTake.Load() {
		return 0, errLeaseCallBlocked
	}
	return k.KeyValue.Update(ctx, key, value, last)
}

func TestALeaseNoPodCanUseIsReportedAndAlarmed(t *testing.T) {
	for _, start := range []string{"absent", "released", "dead holder", "released with an older holder copy"} {
		t.Run("receive down with "+start, func(t *testing.T) {
			rig := newReceiverRig(t, testnats.URL(t), "receive-down-box", "disconnected-pod", nil, testReceiveTiming(), productionLeaseConfig())
			fake := newFakeLeaseClock()
			rig.lease.now = fake.now
			deps := openHealthzDeps(t, rig.client, rig.receiver)
			subscribeRoleLane(t, rig.client)
			deps.roleLane = rig.client
			get := healthzOver(deps)
			putLeaseRecord(t, rig.client.Connection().ConnectedUrl(), "receive-down-box",
				`{"holder":"other","boot":"other","acquisition_id":"other"}`)
			rig.lease.step()
			putLeaseRecord(t, rig.client.Connection().ConnectedUrl(), "receive-down-box",
				`{"holder":"other","boot":"other","acquisition_id":"other"}`)
			rig.lease.step()
			if code, _ := get(); code != http.StatusOK {
				t.Fatalf("control: the advancing other holder did not make the pod ready: %d", code)
			}
			var stale *leaseFailureBucket
			switch start {
			case "absent":
				if err := rig.lease.bucket().Delete(bus.ListenerLeaseKey("receive-down-box")); err != nil {
					t.Fatalf("remove the lease record: %v", err)
				}
			case "released":
				putLeaseRecord(t, rig.client.Connection().ConnectedUrl(), "receive-down-box",
					`{"holder":"other","boot":"other","acquisition_id":"other","released":true}`)
			case "released with an older holder copy":
				kv := rig.lease.bucket()
				older, err := kv.WatchHandle().Get(t.Context(), bus.ListenerLeaseKey("receive-down-box"))
				if err != nil {
					t.Fatalf("read the older holder's record: %v", err)
				}
				stale = &leaseFailureBucket{KeyValue: kv.WatchHandle(), older: older}
				putLeaseRecord(t, rig.client.Connection().ConnectedUrl(), "receive-down-box",
					`{"holder":"newer","boot":"newer","acquisition_id":"newer","released":true}`)
			}
			up := false
			setReceiveSignal(rig.lease, func() bool { return up })
			rig.lease.step()
			if stale != nil {
				kv := rig.lease.bucket()
				rig.lease.kv = bus.NewKeyValue(kv.Legacy(), stale, kv.Streams())
			}
			if start == "dead holder" {
				fake.advance(leaseTTL - time.Nanosecond)
				rig.lease.step()
				if status := rig.lease.Status(); status.FailingReason != "" {
					t.Fatalf("a current other holder was reported unavailable: %+v", status)
				}
				fake.advance(time.Nanosecond)
				rig.lease.step()
			}
			fake.advance(durableTakeoverAlarmAfter - time.Second)
			rig.lease.step()
			if got := durableAlarms(rig.logs); got != 0 {
				t.Fatalf("receive-down failure alarmed before its bound: %d", got)
			}
			fake.advance(time.Second)
			rig.lease.step()
			wantReason := "receive connection"
			if stale != nil {
				wantReason = errLeaseUnproven.Error()
			}
			if status := rig.lease.Status(); status.Holding || status.Failing != durableTakeoverAlarmAfter || !strings.Contains(status.FailingReason, wantReason) {
				t.Fatalf("the unusable receive connection was not reported without a holder: %+v", status)
			}
			if got := durableAlarms(rig.logs); got != 1 {
				t.Fatalf("receive-down failure reached its bound with %d alarms; log:\n%s", got, rig.logs.String())
			}
			if code, body := get(); code != http.StatusOK || body["status"] != "degraded" ||
				body["receive_failing_ms"] != float64(durableTakeoverAlarmAfter.Milliseconds()) ||
				!strings.Contains(bodyString(body, "error"), wantReason) {
				t.Fatalf("a ready pod hid the unavailable receive connection: %d %v", code, body)
			}
			fake.advance(durableTakeoverAlarmEvery)
			rig.lease.step()
			if got := durableAlarms(rig.logs); got != 2 {
				t.Fatalf("receive-down failure did not repeat its alarm after five minutes: %d", got)
			}
			if stale != nil {
				stale.older = nil
			}
			for range 2 {
				putLeaseRecord(t, rig.client.Connection().ConnectedUrl(), "receive-down-box",
					`{"holder":"next","boot":"next","acquisition_id":"next"}`)
				rig.lease.step()
			}
			if code, body := get(); code != http.StatusOK || body["receive_failing_ms"] != nil || bodyString(body, "error") != "" {
				t.Fatalf("a current advancing other holder did not clear the receive failure: %d %v", code, body)
			}
			fake.advance(leaseTTL)
			rig.lease.step()
			if status := rig.lease.Status(); status.Holding || !strings.Contains(status.FailingReason, "receive connection") {
				t.Fatalf("a holder that stopped advancing hid the receive failure: %+v", status)
			}
			up = true
			rig.lease.step()
			if rig.lease.Holding() {
				t.Fatal("the recovered receive connection immediately took an old record")
			}
			fake.advance(leaseTTL)
			rig.lease.step()
			if status := rig.lease.Status(); !status.Holding || status.FailingReason != "" {
				t.Fatalf("the recovered receiver did not take and clear its failure after a fresh TTL: %+v", status)
			}
		})
	}

	for _, operation := range []string{"reads fail", "takes fail after answered reads", "renewals fail"} {
		t.Run(operation, func(t *testing.T) {
			rig := newReceiverRig(t, testnats.URL(t), "failure-box", "failed-pod", nil, testReceiveTiming(), productionLeaseConfig())
			fake := newFakeLeaseClock()
			rig.lease.now = fake.now
			kv := rig.lease.bucket()
			fault := &leaseFailureBucket{KeyValue: kv.WatchHandle()}
			rig.lease.kv = bus.NewKeyValue(kv.Legacy(), fault, kv.Streams())
			deps := openHealthzDeps(t, rig.client, rig.receiver)
			subscribeRoleLane(t, rig.client)
			deps.roleLane = rig.client
			get := healthzOver(deps)
			ready := operation == "renewals fail"
			if ready {
				rig.lease.step()
				if !rig.lease.Holding() {
					t.Fatal("control: the pod did not acquire the usable lease")
				}
				if code, body := get(); code != http.StatusOK {
					t.Fatalf("control: the pod holding the usable lease is not ready: %d %v", code, body)
				}
			}
			switch operation {
			case "reads fail":
				fault.failRead.Store(true)
			case "takes fail after answered reads":
				fault.failTake.Store(true)
			case "renewals fail":
				fault.failRenew.Store(true)
			}
			rig.lease.step()
			fake.advance(durableTakeoverAlarmAfter - time.Second)
			rig.lease.step()
			if got := durableAlarms(rig.logs); got != 0 {
				t.Fatalf("alarm fired %d times before the failure bound", got)
			}
			fake.advance(time.Second)
			rig.lease.step()
			alarms := durableAlarmRecords(rig.logs)
			if len(alarms) != 1 {
				t.Fatalf("lease %s reached its bound with %d ERROR alarms, want one; log:\n%s", operation, len(alarms), rig.logs.String())
			}
			reason, _ := alarms[0]["reason"].(string)
			if !strings.Contains(reason, "failed-pod") || !strings.Contains(reason, errLeaseCallBlocked.Error()) || alarms[0]["waited_ms"] != float64(durableTakeoverAlarmAfter.Milliseconds()) {
				t.Fatalf("alarm does not name the pod, call failure and duration: %v", alarms[0])
			}
			code, body := get()
			want := http.StatusServiceUnavailable
			if ready {
				want = http.StatusOK
				if body["status"] != "degraded" {
					t.Fatalf("a previously ready pod hid the lease failure: %d %v", code, body)
				}
			}
			reported, _ := body["error"].(string)
			if code != want || !strings.Contains(reported, errLeaseCallBlocked.Error()) || body["receive_failing_ms"] != float64(durableTakeoverAlarmAfter.Milliseconds()) {
				t.Fatalf("lease %s /healthz = %d %v, want %d with the first failure's duration", operation, code, body, want)
			}
			if body["active_instance"] != nil && body["active_instance"] != "" {
				t.Fatalf("a record with no renewal for longer than TTL names an active pod: %v", body)
			}
			fake.advance(durableTakeoverAlarmEvery - time.Second)
			rig.lease.step()
			if got := durableAlarms(rig.logs); got != 1 {
				t.Fatalf("alarm repeated before 5 minutes: %d", got)
			}
			fake.advance(time.Second)
			rig.lease.step()
			if got := durableAlarms(rig.logs); got != 2 {
				t.Fatalf("alarm did not repeat after 5 minutes: %d", got)
			}
			fault.failRead.Store(false)
			fault.failTake.Store(false)
			fault.failRenew.Store(false)
			for range 4 {
				rig.lease.step()
			}
			if code, body := get(); code != http.StatusOK || strings.Contains(bodyString(body, "error"), errLeaseCallBlocked.Error()) || body["receive_failing_ms"] != nil {
				t.Fatalf("a usable lease did not clear the failure: %d %v", code, body)
			}
		})
	}
}

func bodyString(body map[string]any, key string) string {
	value, _ := body[key].(string)
	return value
}
