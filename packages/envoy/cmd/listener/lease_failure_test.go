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
}

var errLeaseCallBlocked = errors.New("test: the lease call is refused")

func (k *leaseFailureBucket) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if k.failRead.Load() {
		return nil, errLeaseCallBlocked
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
