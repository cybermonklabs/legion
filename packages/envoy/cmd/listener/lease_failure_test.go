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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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

func answerLeaseReads(pod *leaseAnswerPod, shown leaseAnswer) *int {
	refused := 0
	pod.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if !call.write {
			return shown
		}
		answer := through()
		if answer.err != nil {
			refused++
		}
		return answer
	}
	return &refused
}

func (r *leaseAnswerRig) stepUntilRefused(refused *int) {
	r.t.Helper()
	r.step(r.a)
	for range int(leaseTTL / leaseStandbyPoll) {
		if *refused > 0 {
			break
		}
		r.advance(leaseStandbyPoll)
		r.step(r.a)
	}
	if status := r.a.Status(); *refused != 1 || status.Holding || status.FailingReason != "" {
		r.t.Fatalf("control: %d writes refused, %+v; want the first refusal, no hold and no failure yet", *refused, status)
	}
}

func TestALeaseRecordThePodsCopyNeverShowsIsReportedAndAlarmed(t *testing.T) {
	t.Parallel()
	dead := leaseFields{Holder: "pod-dead", Boot: "dead", AcquisitionID: "dead"}
	missing := leaseAnswer{err: jetstream.ErrKeyNotFound}
	for _, row := range []struct {
		name, action string
		begin        func(r *leaseAnswerRig) leaseAnswer
		timed        bool
	}{
		{name: "no record from the start", action: "take", begin: func(r *leaseAnswerRig) leaseAnswer {
			r.store.put(dead)
			return missing
		}},
		{name: "no record after one", action: "take", timed: true, begin: func(r *leaseAnswerRig) leaseAnswer {
			r.store.put(dead)
			r.step(r.a)
			return missing
		}},
		{name: "the released record before it", action: "take", begin: func(r *leaseAnswerRig) leaseAnswer {
			r.store.put(leaseFields{Holder: "pod-older", Boot: "older", AcquisitionID: "older", Released: true})
			shown := leaseAnswer{entry: r.store.latest()}
			r.store.put(dead)
			return shown
		}},
		{name: "the pod's own record before it", action: "renew", begin: func(r *leaseAnswerRig) leaseAnswer {
			r.step(r.a)
			shown := leaseAnswer{entry: r.store.latest()}
			r.advance(leaseTTL)
			r.store.put(dead)
			return shown
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			logs := &cmdtest.LockedBuffer{}
			r.a.logger = logging.NewWithWriter(leaseTestMachine, logs)
			r.stepUntilRefused(answerLeaseReads(r.a, row.begin(r)))

			r.advance(leaseTTL - time.Nanosecond)
			r.step(r.a)
			if status := r.a.Status(); status.FailingReason != "" {
				t.Fatalf("writes refused for less than a TTL read as a lease failure: %+v", status)
			}
			r.advance(time.Nanosecond)
			r.step(r.a)
			if status := r.a.Status(); status.Holding || status.Failing != 0 || !strings.Contains(status.FailingReason, row.action+" lease") {
				t.Fatalf("writes refused for a TTL over a record the copy does not show: %+v, want a %s failure that starts now", status, row.action)
			}
			if got := durableAlarms(logs); got != 0 {
				t.Fatalf("the failure alarmed %d times as it started", got)
			}
			r.advance(durableTakeoverAlarmAfter)
			r.step(r.a)
			if status := r.a.Status(); status.Failing != durableTakeoverAlarmAfter {
				t.Fatalf("the standing failure = %+v, want it timed from its start, %s", status, durableTakeoverAlarmAfter)
			}
			if got := durableAlarms(logs); got != 1 {
				t.Fatalf("the failure reached its bound with %d alarms, want one; log:\n%s", got, logs.String())
			}

			r.a.link.fault = nil
			r.step(r.a)
			if status := r.a.Status(); status.Holding != row.timed || status.FailingReason != "" {
				t.Fatalf("the first poll that shows the dead holder's record = %+v, want the failure cleared and a hold %v: only a pod that had timed the record needs no new TTL", status, row.timed)
			}
			r.advance(leaseTTL)
			r.step(r.a)
			if status := r.a.Status(); !status.Holding || status.FailingReason != "" {
				t.Fatalf("a TTL after the copy caught up: %+v, want pod-a holding", status)
			}
		})
	}
}

func TestATakeLostToAnotherPodAfterTheCopyCaughtUpIsNoLeaseFailure(t *testing.T) {
	t.Parallel()
	r := newLeaseAnswerRig(t)
	r.store.put(leaseFields{Holder: "pod-dead", Boot: "dead", AcquisitionID: "dead"})
	r.step(r.a)
	r.step(r.b)
	r.stepUntilRefused(answerLeaseReads(r.a, leaseAnswer{err: jetstream.ErrKeyNotFound}))
	r.advance(leaseTTL)
	lost := r.answerOnce(isLeaseWrite, "after another pod's take", 0)
	r.step(r.a)
	if !*lost || !r.b.Holding() {
		t.Fatalf("control: pod-a's take was reached %v, pod-b holds %v; want it lost to pod-b", *lost, r.b.Holding())
	}
	if status := r.a.Status(); status.FailingReason != "" {
		t.Fatalf("a take lost to the pod that now holds reads as a lease failure: %+v", status)
	}
}

func TestALaggingPollIsNoLeaseFailureUntilATTLAfterThePodLastKnewTheRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		begin func(r *leaseAnswerRig) leaseAnswerEntry
	}{
		{name: "a standby whose polls answered until now", begin: func(r *leaseAnswerRig) leaseAnswerEntry {
			live := leaseFields{Holder: "pod-live", Boot: "live", AcquisitionID: "live"}
			r.store.put(live)
			older := r.store.latest()
			for range 2 * int(leaseTTL/leaseStandbyPoll) {
				r.advance(leaseStandbyPoll)
				r.store.put(live)
				r.step(r.a)
			}
			return older
		}},
		{name: "a holder that has just released the lease", begin: func(r *leaseAnswerRig) leaseAnswerEntry {
			r.step(r.a)
			for range 2 * int(leaseTTL/leaseRenewEvery) {
				r.advance(leaseRenewEvery)
				r.step(r.a)
			}
			older := r.store.latest()
			r.a.GiveUp(r.a.Status().Term)
			r.step(r.a)
			if record := r.store.record(); !record.Released {
				r.t.Fatalf("control: pod-a did not release the lease: %+v", record.leaseFields)
			}
			return older
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLeaseAnswerRig(t)
			answerLeaseReads(r.a, leaseAnswer{entry: row.begin(r)})
			for _, wait := range []time.Duration{leaseStandbyPoll, leaseTTL - leaseStandbyPoll - time.Nanosecond} {
				r.advance(wait)
				r.step(r.a)
				if status := r.a.Status(); status.FailingReason != "" {
					t.Fatalf("a lagging poll less than a TTL after the pod last knew the record reads as a lease failure: %+v", status)
				}
			}
			r.advance(time.Nanosecond)
			r.step(r.a)
			if status := r.a.Status(); status.Holding || !strings.Contains(status.FailingReason, "read lease") || !strings.Contains(status.FailingReason, errLeaseUnproven.Error()) {
				t.Fatalf("a copy that lagged for a TTL = %+v, want a lease read failure", status)
			}
		})
	}
}

func TestAlternatingAbsentAndDeadReadsStillTakeOverAfterOneTTL(t *testing.T) {
	t.Parallel()
	r := newLeaseAnswerRig(t)
	r.store.put(leaseFields{Holder: "pod-dead", Boot: "dead", AcquisitionID: "dead"})
	reads := 0
	r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if call.write {
			return through()
		}
		reads++
		if reads%2 == 0 {
			return leaseAnswer{err: jetstream.ErrKeyNotFound}
		}
		return through()
	}
	r.step(r.a)
	if r.a.Holding() {
		t.Fatal("control: pod-a took a dead holder's record on its first sighting")
	}
	steps := int(leaseTTL / leaseStandbyPoll)
	for step := 1; step < steps; step++ {
		r.advance(leaseStandbyPoll)
		r.step(r.a)
		if r.a.Holding() {
			t.Fatalf("pod-a took the dead holder's record after %s, want after %s", time.Duration(step)*leaseStandbyPoll, leaseTTL)
		}
	}
	r.advance(leaseStandbyPoll)
	r.step(r.a)
	status := r.a.Status()
	if !status.Holding || status.How != leaseTakenExpired {
		t.Fatalf("after one TTL of alternating absent and dead reads: %+v, want holding via %s", status, leaseTakenExpired)
	}
}

func bodyString(body map[string]any, key string) string {
	value, _ := body[key].(string)
	return value
}
