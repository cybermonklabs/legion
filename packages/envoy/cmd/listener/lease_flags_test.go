package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// stale_binding is set by a holder that subscribed beside a push binding it did not wait out;
// every renewal, the release and the next take-over carry it, and that take-over's term must
// settle though the record was released; a holder that finds the durable not push-bound clears
// it. A call for a term that is no longer current changes nothing.
func TestLeaseStaleBindingIsSetCarriedAndCleared(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	a.SetStaleBinding(a.Status().Term, true)
	for renewal := range 2 {
		clock.advance(leaseRenewEvery)
		a.step()
		if record, _ := readLease(t, kv); !record.StaleBinding || record.Unsettled {
			t.Fatalf("record after renewal %d = %+v, want stale_binding set and not unsettled", renewal+1, record.leaseFields)
		}
	}
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.StaleBinding || record.Unsettled {
		t.Fatalf("released record = %+v, want released carrying stale_binding", record.leaseFields)
	}

	b.step()
	status := b.Status()
	if !status.Holding || status.How != leaseTakenReleased || !status.Settle {
		t.Fatalf("status = %+v, want pod-b holding from a released record, a term that must settle for its stale binding", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.StaleBinding || !record.Unsettled {
		t.Fatalf("record = %+v, want pod-b's carrying stale_binding, unsettled", record.leaseFields)
	}
	b.SetStaleBinding(status.Term-1, false)
	b.Settled(status.Term - 1)
	clock.advance(leaseRenewEvery)
	b.step()
	if record, _ := readLease(t, kv); !record.StaleBinding || !record.Unsettled {
		t.Fatalf("record after calls for an earlier term = %+v, want both flags kept", record.leaseFields)
	}
	b.SetStaleBinding(status.Term, false)
	b.Settled(status.Term)
	clock.advance(leaseRenewEvery)
	b.step()
	if record, _ := readLease(t, kv); record.StaleBinding || record.Unsettled {
		t.Fatalf("record after the durable read not push-bound and the hold ended = %+v, want both flags cleared", record.leaseFields)
	}
}

// unsettled is written from the acquiring write of a term that must settle. A release before that
// term's settle hold ends keeps it, so the next holder's term must settle too, though it takes a
// released record; once the hold ends it is cleared, and a release then, with nothing handed back
// (no Unsettle), hands over a term that need not settle.
func TestLeaseUnsettledIsHandedOnByAReleaseBeforeTheHoldEnds(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	putLease(t, kv, `{"holder":"pod-dead","boot":"0011223344556677","released":false}`)
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	c := testLease(kv, "pod-c", productionLeaseConfig(), clock.now)
	a.step()
	clock.advance(leaseTTL)
	a.step()
	if status := a.Status(); !status.Holding || status.How != leaseTakenExpired || !status.Settle {
		t.Fatalf("pod-a status = %+v, want held over an expired record, settling", status)
	}
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release pod-a: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || record.StaleBinding {
		t.Fatalf("record released mid-hold = %+v, want released, still unsettled", record.leaseFields)
	}

	b.step()
	status := b.Status()
	if !status.Holding || status.How != leaseTakenReleased || !status.Settle {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling for the unsettled term before it", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.Unsettled {
		t.Fatalf("record = %+v, want pod-b's, unsettled", record.leaseFields)
	}
	b.Settled(status.Term)
	clock.advance(leaseRenewEvery)
	b.step()
	if record, _ := readLease(t, kv); record.Unsettled {
		t.Fatalf("record after pod-b's hold ended = %+v, want unsettled cleared", record.leaseFields)
	}
	if err := b.Release(context.Background()); err != nil {
		t.Fatalf("release pod-b: %v", err)
	}

	c.step()
	if status := c.Status(); !status.Holding || status.How != leaseTakenReleased || status.Settle {
		t.Fatalf("pod-c status = %+v, want held from a released record, not settling", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-c" || record.Unsettled || record.StaleBinding {
		t.Fatalf("record = %+v, want pod-c's with neither flag", record.leaseFields)
	}
}

// A term stopped while its renewals have lapsed releases the record unsettled, whatever its own
// flags stand at: the lapse dropped what it held and what the durable pushed it without an ack,
// and those come back only at their ack wait, so the next holder must settle as it would have over
// the expired record this release replaces. A release that wrote the lapsed term's own clean flags
// would let the standby that takes the record deliver new messages at once, ahead of the dropped
// ones.
func TestLeaseAStopDuringALapseReleasesTheRecordUnsettled(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	status := a.Status()
	if !status.Holding {
		t.Fatalf("pod-a status = %+v, want held from an absent record", status)
	}
	// Its settle hold ended: the term holds nothing back.
	a.Settled(status.Term)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Unsettled {
		t.Fatalf("record of a settled term = %+v, want not unsettled", record.leaseFields)
	}

	// The lease connection stalls past the term's validity: the renewals lapse, and SIGTERM
	// arrives before one resumes.
	clock.advance(leaseTTL)
	if a.Holding() {
		t.Fatal("pod-a still holds the lease past its validity")
	}
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release pod-a: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled {
		t.Fatalf("record released during a lapse = %+v, want released, unsettled", record.leaseFields)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling", next)
	}
}

// A graceful stop that hands messages back marks its term unsettled (Unsettle), so its release
// carries unsettled and the next holder's term settles; no renewal before it sets the flag. A call
// for a term that is no longer current changes nothing.
func TestLeaseAGracefulReleaseCarriesUnsettled(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677","released":true}`)
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	status := a.Status()
	if !status.Holding || status.How != leaseTakenReleased || status.Settle {
		t.Fatalf("pod-a status = %+v, want held from a released record, not settling", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-a" || record.Unsettled {
		t.Fatalf("record after pod-a's acquisition = %+v, want pod-a's, not unsettled", record.leaseFields)
	}
	for renewal := range 2 {
		clock.advance(leaseRenewEvery)
		a.step()
		if record, _ := readLease(t, kv); record.Unsettled {
			t.Fatalf("record after renewal %d = %+v, want not unsettled", renewal+1, record.leaseFields)
		}
	}
	a.Unsettle(status.Term - 1)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Unsettled {
		t.Fatalf("record after Unsettle for an earlier term = %+v, want not unsettled", record.leaseFields)
	}

	a.Unsettle(status.Term)
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release pod-a: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled {
		t.Fatalf("record after the graceful release = %+v, want released, unsettled", record.leaseFields)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling for the messages handed back", next)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.Unsettled {
		t.Fatalf("record after pod-b's acquisition = %+v, want pod-b's, unsettled", record.leaseFields)
	}
}

// dropListenerState deletes the listener state bucket's stream under kv, as an operator's delete
// or a store lost with its server drops it.
func dropListenerState(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	js, err := kv.Conn().JetStream()
	if err != nil {
		t.Fatalf("JetStream beside the lease: %v", err)
	}
	if err := js.DeleteStream("KV_" + bus.ListenerStateBucket); err != nil {
		t.Fatalf("delete the listener state bucket: %v", err)
	}
}

// remakeListenerState makes the listener state bucket again under kv, empty, as the reopen of the
// first pod to find it gone does (lease.reopenBucket, openListenerState).
func remakeListenerState(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	if _, err := openListenerState(t.Context(), kv.Conn(), 1, listenerStateRequestWait); err != nil {
		t.Fatalf("make the listener state bucket again: %v", err)
	}
}

// A listener state bucket whose stream is deleted while the pods run, and made again empty by the
// reopen of the first pod to find it gone, holds no record while the holder's term still runs: the
// holder's next renewal finds its record gone and it steps down, dropping what it had in hand, which
// the durable sends again only at its ack wait. The pod that takes the absent record must settle,
// holding what it receives until those messages are in its hands, or it delivers newer messages
// before them and a session's order breaks. So a pod that has read or written a record of the key,
// or seen the bucket's stream answer no call, takes an absent record as one carrying unsettled: the
// old holder after its step-down, a standby that read the holder's record whether or not it saw the
// bucket gone, and a pod that saw the bucket gone before it read any record.
//
// Such a pod takes the absent record only at its first poll a full ttl after it first found it
// absent, as it takes an unreleased record that has stayed unchanged that long. The old holder holds
// until the start of its last renewal before the loss + ttl - margin, however its later renewals
// fail, and a term that settles subscribes to the durable at once, beside any binding: a take any
// sooner has two pods holding, both subscribed to the durable and both relaying its sessions. Here
// pod-a is not stepped after the loss unless a row says so, so it holds as long as a holder whose
// every later call fails would, and no two pods may hold at once after any step. Before, such a pod
// took the absent record at its first poll, while pod-a held for up to 4 s more.
//
// A pod that has done neither takes an absent record at once and does not settle, as a machine's
// first pod does. pod-a still holds then, but that term counts a push binding as a pre-lease build's
// and waits it out before it subscribes or relays (durableReceiver.serve), and pod-a's own
// subscription is such a binding, so the two do not both receive.
func TestLeaseAnAbsentRecordAfterTheBucketWasLostIsTakenAsOneThatMustSettle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// settle is whether the taker's term settles, and so whether it takes the absent record
		// only a ttl after it first found it absent, rather than at once.
		settle bool
		// lose drops the bucket and makes it again around pod-a, the holder, and returns the pod
		// whose next round finds the record absent.
		lose func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, a *lease) *lease
	}{
		{name: "the holder after its renewal found its record gone", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, a *lease) *lease {
			dropListenerState(t, kv)
			clock.advance(leaseRenewEvery)
			a.step()
			remakeListenerState(t, kv)
			clock.advance(leaseRenewEvery)
			a.step()
			if a.Holding() {
				t.Fatalf("pod-a still holds after its renewal on the bucket made again: %+v", a.Status())
			}
			return a
		}},
		{name: "a standby that read the holder's record and missed the bucket's loss", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, _ *lease) *lease {
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			b.step()
			dropListenerState(t, kv)
			remakeListenerState(t, kv)
			return b
		}},
		{name: "a standby that read the holder's record, after the holder's renewal found the stream gone", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, a *lease) *lease {
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			b.step()
			dropListenerState(t, kv)
			clock.advance(leaseRenewEvery)
			a.step()
			remakeListenerState(t, kv)
			clock.advance(leaseStandbyPoll)
			return b
		}},
		{name: "a standby that read the holder's record and then found the stream gone", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, _ *lease) *lease {
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			b.step()
			dropListenerState(t, kv)
			clock.advance(leaseRenewEvery)
			b.step()
			remakeListenerState(t, kv)
			clock.advance(leaseStandbyPoll)
			return b
		}},
		{name: "a pod that saw the bucket gone before it read any record", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, _ *lease) *lease {
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			dropListenerState(t, kv)
			b.step()
			remakeListenerState(t, kv)
			return b
		}},
		{name: "a pod that neither read a record nor saw the bucket gone", lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, _ *lease) *lease {
			dropListenerState(t, kv)
			remakeListenerState(t, kv)
			return testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
			a.step()
			if !a.Holding() {
				t.Fatalf("pod-a did not take the lease: %+v", a.Status())
			}
			taker := row.lose(t, kv, clock, a)
			// The taker's next poll is the first to find the record absent.
			absent := clock.now()
			for {
				taker.step()
				if row.settle && taker != a && taker.Holding() && a.Holding() {
					t.Fatalf("%s took the absent record %s after it first found it absent, while pod-a still held: %+v",
						taker.instance, clock.now().Sub(absent), taker.Status())
				}
				if taker.Holding() {
					break
				}
				if clock.now().Sub(absent) >= leaseTTL {
					t.Fatalf("%s did not take the absent record at its poll %s after it first found it absent: %+v", taker.instance, leaseTTL, taker.Status())
				}
				clock.advance(leaseStandbyPoll)
			}
			want := time.Duration(0)
			if row.settle {
				want = leaseTTL
			}
			if waited := clock.now().Sub(absent); waited != want {
				t.Fatalf("%s took the absent record %s after it first found it absent, want %s", taker.instance, waited, want)
			}
			status := taker.Status()
			if !status.Holding || status.How != leaseTakenAbsent || status.Settle != row.settle {
				t.Fatalf("status = %+v, want holding, taken from an absent record, settle %v", status, row.settle)
			}
			if record, _ := readLease(t, kv); record.Unsettled != row.settle {
				t.Fatalf("record = %+v, want unsettled %v", record.leaseFields, row.settle)
			}
		})
	}
}

// deleteLease deletes the lease record, as an operator's delete does, leaving a delete marker that
// reads as no record.
func deleteLease(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	if err := kv.Delete(leaseTestKey); err != nil {
		t.Fatalf("delete the lease record: %v", err)
	}
}

// pollUntilHeld steps l a standby poll apart, from a poll now, until it holds the lease, and returns
// how long after that first poll it took it. It fails the test once 2 ttl have passed with no take.
func pollUntilHeld(t *testing.T, l *lease, clock *fakeLeaseClock) time.Duration {
	t.Helper()
	start := clock.now()
	for {
		l.step()
		if l.Holding() {
			return clock.now().Sub(start)
		}
		if clock.now().Sub(start) >= 2*leaseTTL {
			t.Fatalf("%s took no lease within %s: %+v", l.instance, 2*leaseTTL, l.Status())
		}
		clock.advance(leaseStandbyPoll)
	}
}

// A pod times an absent record the bucket may have lost (lease.absentLost) only across a run of
// polls that each find it absent, from the first of them: a poll that reads a record, one whose
// read fails, one made while its receive connection is down, and its own take end the run, and it
// takes the record a full ttl after the next poll that finds it absent. Polls a standby poll apart
// see every record written after the run began and held for longer than a poll; a failed read, a
// down connection or a hold can each miss one written and lost again meanwhile, whose holder may
// still be inside its validity. Here pod-b knows pod-gone's record, which is then deleted, so no
// pod holds, and each row ends pod-b's run 1 s in, leaving the record absent.
func TestLeaseTimesAnAbsentRecordOnlyAcrossPollsThatEachFindItAbsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, b *lease, signal *receiveSignal)
	}{
		{name: "a poll that reads a record", end: func(t *testing.T, kv bus.KeyValue, _ *fakeLeaseClock, b *lease, _ *receiveSignal) {
			putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
			b.step()
			deleteLease(t, kv)
		}},
		{name: "a poll whose read fails", end: func(t *testing.T, kv bus.KeyValue, _ *fakeLeaseClock, b *lease, _ *receiveSignal) {
			dropListenerState(t, kv)
			b.step()
			remakeListenerState(t, kv)
		}},
		{name: "a poll while the receive connection is down", end: func(_ *testing.T, _ bus.KeyValue, _ *fakeLeaseClock, b *lease, signal *receiveSignal) {
			signal.down()
			b.step()
			signal.backUp()
		}},
		{name: "its own take", end: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, b *lease, _ *receiveSignal) {
			pollUntilHeld(t, b, clock)
			deleteLease(t, kv)
			clock.advance(leaseRenewEvery)
			b.step()
			if b.Holding() {
				t.Fatalf("pod-b still holds after its renewal found its record deleted: %+v", b.Status())
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			signal := newReceiveSignal()
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			setReceiveSignal(b, signal.get)
			putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677"}`)
			b.step()
			deleteLease(t, kv)
			for range 2 {
				b.step()
				clock.advance(leaseStandbyPoll)
			}
			row.end(t, kv, clock, b, signal)
			if waited := pollUntilHeld(t, b, clock); waited != leaseTTL {
				t.Fatalf("pod-b took the absent record %s after the run's end, want %s: a new run from its next poll", waited, leaseTTL)
			}
			if status := b.Status(); status.How != leaseTakenAbsent || !status.Settle {
				t.Fatalf("status = %+v, want taken from an absent record, settling", status)
			}
		})
	}
}
