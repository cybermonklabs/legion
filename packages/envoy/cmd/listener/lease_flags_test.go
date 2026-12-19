package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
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

// ack_wait_owed is the ack wait the releasing term still owed its successor: a term that must
// settle owes one from its acquiring write until its settle hold ends (Settled). Every release
// writes the debt as the term stands and every acquiring write writes it false. A released record
// carrying unsettled is a candidate for a clean hand-back (leaseStatus.HandBack) unless it
// carries ack_wait_owed or stale_binding. A call for a term that is no longer current changes
// nothing.
func TestLeaseAckWaitOwedIsTheTermsDebtAndDecidesTheHandBack(t *testing.T) {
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
	status := a.Status()
	if !status.Holding || status.How != leaseTakenExpired || !status.Settle || status.HandBack() {
		t.Fatalf("pod-a status = %+v, want held over an expired record, settling, no hand-back", status)
	}
	a.SetStaleBinding(status.Term, true)
	// A term that must settle goes on owing the ack wait past its subscribe: what the dead holder
	// had comes back at its ack wait, whatever this pod has subscribed to, and only its settle
	// hold's end says otherwise.
	a.SetReceiving(status.Term)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.AckWaitOwed {
		t.Fatalf("record after pod-a's renewal = %+v, want ack_wait_owed left to the release", record.leaseFields)
	}
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release pod-a: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || !record.AckWaitOwed || !record.StaleBinding {
		t.Fatalf("record released mid-hold = %+v, want released, unsettled, owing an ack wait, with a stale binding", record.leaseFields)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle || next.HandBack() {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling, no hand-back: an ack wait is owed", next)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || record.AckWaitOwed || !record.StaleBinding || !record.Unsettled {
		t.Fatalf("record = %+v, want pod-b's, unsettled, with a stale binding, owing nothing", record.leaseFields)
	}
	b.Settled(next.Term - 1)
	b.Unsettle(next.Term)
	if err := b.Release(context.Background()); err != nil {
		t.Fatalf("release pod-b: %v", err)
	}
	if record, _ := readLease(t, kv); !record.AckWaitOwed {
		t.Fatalf("record released after a Settled for an earlier term = %+v, want the debt kept", record.leaseFields)
	}

	b2 := testLease(kv, "pod-b2", productionLeaseConfig(), clock.now)
	b2.step()
	settled := b2.Status()
	if !settled.Holding || !settled.Settle || settled.HandBack() {
		t.Fatalf("pod-b2 status = %+v, want held from a released record, settling, no hand-back", settled)
	}
	b2.Settled(settled.Term)
	b2.Unsettle(settled.Term)
	// The durable read not push-bound before pod-b2 subscribed: the stale binding the record
	// carried is gone, so the record it releases is a hand-back candidate.
	b2.SetStaleBinding(settled.Term, false)
	if err := b2.Release(context.Background()); err != nil {
		t.Fatalf("release pod-b2: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || record.AckWaitOwed || record.StaleBinding {
		t.Fatalf("record handed back after the hold ended = %+v, want released, unsettled, owing nothing, with no stale binding", record.leaseFields)
	}

	c.step()
	if status := c.Status(); !status.Holding || status.How != leaseTakenReleased || !status.Settle || !status.HandBack() {
		t.Fatalf("pod-c status = %+v, want held from a released record, settling as a hand-back candidate", status)
	}
}

// Every settling term owes its successor an ack wait until its own settle hold ends, a term
// taken from a hand-back candidate included: what the stopping pod handed back is back at the
// hand-back delay, but only this term's hold knows it has it. So a term that stops, or gives the
// lease up, before it subscribes (a Stop during prepare, a holder stuck on its durable) releases
// the record owing the ack wait; so does one that subscribed and was recorded receiving, since
// receiving says nothing of what is in hand; and only Settled, which the hold's end calls - on
// the durable's count or on the hand-back's mark - clears it.
func TestLeaseEverySettlingTermOwesTheAckWaitUntilItsHoldEnds(t *testing.T) {
	t.Parallel()
	clock := newFakeLeaseClock()
	for _, row := range []struct {
		name string
		// receiving is whether the term's subscription was recorded, and settled whether its
		// settle hold ended before the release.
		receiving bool
		settled   bool
		owed      bool
	}{
		{"stopped before it subscribed", false, false, true},
		{"stopped while its hold ran", true, false, true},
		{"stopped once its hold had ended", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			kv := leaseBucket(t)
			putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677","released":true,"unsettled":true}`)
			a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
			a.step()
			status := a.Status()
			if !status.Holding || status.How != leaseTakenReleased || !status.Settle || !status.HandBack() {
				t.Fatalf("pod-a status = %+v, want held from a hand-back candidate, settling", status)
			}
			if row.receiving {
				a.SetReceiving(status.Term)
			}
			if row.settled {
				a.Settled(status.Term)
			}
			if err := a.Release(context.Background()); err != nil {
				t.Fatalf("release pod-a: %v", err)
			}
			record, _ := readLease(t, kv)
			if !record.Released || record.Unsettled == row.settled || record.AckWaitOwed != row.owed {
				t.Fatalf("record released %s = %+v, want released, unsettled %v, ack_wait_owed %v",
					row.name, record.leaseFields, !row.settled, row.owed)
			}
		})
	}
}

// A term stopped while its renewals have lapsed releases the record unsettled and owing an ack
// wait, whatever its own flags stand at: the lapse dropped what it held and what the durable
// pushed it without an ack, and those come back only at their ack wait, so the next holder must
// settle for one as it would have over the expired record this release replaces. A release that
// wrote the lapsed term's own clean flags would let the standby that takes the record deliver
// new messages at once, ahead of the dropped ones.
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
	// Its settle hold ended and it subscribed: the term owes nothing and holds nothing back.
	a.Settled(status.Term)
	a.SetReceiving(status.Term)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Unsettled || record.AckWaitOwed {
		t.Fatalf("record of a settled term = %+v, want neither flag", record.leaseFields)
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
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || !record.AckWaitOwed {
		t.Fatalf("record released during a lapse = %+v, want released, unsettled, owing an ack wait", record.leaseFields)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle || next.HandBack() {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling for an ack wait, no hand-back", next)
	}
}

// A released record makes the term that takes it a hand-back candidate by what it carries and by
// nothing else: unsettled, so its holder handed messages back, without ack_wait_owed, so it owed
// its successor nothing of its own, and without stale_binding, so no lost node's binding was open
// beside its subscription. How long the record has stood does not enter into it - a record
// released to no standby at all reads the same - and neither does the take-over's own timing: a
// candidate holds for the ack wait like any other settling term until the mark of the stop it
// took the record from is there (HandBackMarked), and that mark is keyed by the revision the
// term replaced. The judgement reads the bucket for a candidate alone, and a term that is no
// longer current is no candidate.
func TestLeaseAHandBackCandidateIsJudgedByItsMarkAlone(t *testing.T) {
	t.Parallel()
	const handedBack = `{"holder":"pod-gone","boot":"0011223344556677","released":true,"unsettled":true}`
	for _, row := range []struct {
		name      string
		record    string
		after     time.Duration
		candidate bool
	}{
		{"released unsettled", handedBack, 0, true},
		{"released unsettled long ago, no pod running to take it", handedBack, lingerUntaken + 200*time.Millisecond, true},
		{"released beside a lost node's binding", `{"holder":"pod-gone","boot":"0011223344556677","released":true,"unsettled":true,"stale_binding":true}`, 0, false},
		{"released owing an ack wait", `{"holder":"pod-gone","boot":"0011223344556677","released":true,"unsettled":true,"ack_wait_owed":true}`, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			replaced := putLease(t, kv, row.record)
			time.Sleep(row.after)
			a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
			// A step whose read or write of the record fails under a loaded run (the -race build of
			// the whole package) takes nothing and leaves the record as it stands, so the row steps
			// until pod-a holds, as the lease's own loop does at its next round: what the row judges
			// is how the term that takes the record reads it, not which step took it.
			status := testwait.Until(t, "pod-a to take the released record", func() (leaseStatus, bool) {
				a.step()
				s := a.Status()
				return s, s.Holding
			})
			if !status.Holding || status.How != leaseTakenReleased || !status.Settle || status.HandBack() != row.candidate {
				t.Fatalf("pod-a status = %+v, want held from a released record, settling, hand-back candidate %v", status, row.candidate)
			}
			if row.candidate && status.Replaced != replaced {
				t.Fatalf("pod-a's term replaced revision %d, want the released record's %d: the mark is keyed by it", status.Replaced, replaced)
			}
			ctx := context.Background()
			if marked, err := a.HandBackMarked(ctx, status.Term); marked || err != nil {
				t.Fatalf("the term reads marked %v (%v) with no mark written, want unmarked: the hold keeps its ack wait", marked, err)
			}
			putHandBackMark(t, kv, leaseTestMachine, replaced)
			marked, err := a.HandBackMarked(ctx, status.Term)
			if err != nil || marked != row.candidate {
				t.Fatalf("the term reads marked %v (%v) with the mark for revision %d written, want %v", marked, err, replaced, row.candidate)
			}
			if marked, err := a.HandBackMarked(ctx, status.Term+1); marked || err != nil {
				t.Fatalf("a term that is no longer current reads marked %v (%v), want unmarked", marked, err)
			}
		})
	}
}

// receiving is written false by every acquiring write, set by SetReceiving once the holder's
// subscription is up and kept by every renewal, and written false by the release. A graceful stop
// that hands messages back marks its term unsettled (Unsettle), so its release carries unsettled
// and the next holder's term settles. A call for a term that is no longer current changes nothing.
// Successor tells the pod that released whether another pod has taken the record and whether that
// holder is receiving.
func TestLeaseReceivingIsWrittenAndAGracefulReleaseCarriesUnsettled(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	putLease(t, kv, `{"holder":"pod-gone","boot":"0011223344556677","released":true,"receiving":true}`)
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	status := a.Status()
	if !status.Holding || status.How != leaseTakenReleased || status.Settle {
		t.Fatalf("pod-a status = %+v, want held from a released record, not settling", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-a" || record.Receiving || record.Unsettled {
		t.Fatalf("record after pod-a's acquisition = %+v, want pod-a's, not receiving, not unsettled", record.leaseFields)
	}
	a.SetReceiving(status.Term - 1)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Receiving {
		t.Fatalf("record after SetReceiving for an earlier term = %+v, want not receiving", record.leaseFields)
	}
	a.SetReceiving(status.Term)
	for renewal := range 2 {
		clock.advance(leaseRenewEvery)
		a.step()
		if record, _ := readLease(t, kv); !record.Receiving || record.Unsettled {
			t.Fatalf("record after renewal %d = %+v, want receiving, not unsettled", renewal+1, record.leaseFields)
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
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || record.Receiving {
		t.Fatalf("record after the graceful release = %+v, want released, unsettled, not receiving", record.leaseFields)
	}
	if taken, receiving, err := a.Successor(); err != nil || taken || receiving {
		t.Fatalf("pod-a reads a successor taken %v, receiving %v (%v) over its own released record, want none", taken, receiving, err)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling for the messages handed back", next)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.Unsettled || record.Receiving {
		t.Fatalf("record after pod-b's acquisition = %+v, want pod-b's, unsettled, not receiving", record.leaseFields)
	}
	if taken, receiving, err := a.Successor(); err != nil || !taken || receiving {
		t.Fatalf("pod-a reads a successor taken %v, receiving %v (%v) before pod-b subscribed, want taken, not receiving", taken, receiving, err)
	}
	b.SetReceiving(next.Term)
	clock.advance(leaseRenewEvery)
	b.step()
	if taken, receiving, err := a.Successor(); err != nil || !taken || !receiving {
		t.Fatalf("pod-a reads a successor taken %v, receiving %v (%v) once pod-b's record says so, want taken and receiving", taken, receiving, err)
	}
	if taken, receiving, err := b.Successor(); err != nil || taken || receiving {
		t.Fatalf("pod-b reads a successor taken %v, receiving %v (%v) over its own record, want none", taken, receiving, err)
	}
}

// A running lease writes receiving at once on SetReceiving rather than at its next renewal, so a
// pod that stopped gracefully lets go of the deliver subject a renewal sooner.
func TestLeaseSetReceivingIsWrittenAtOnce(t *testing.T) {
	// Not parallel: the record must say receiving within 500 ms of SetReceiving.
	kv := leaseBucket(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := testLease(kv, "pod-a", productionLeaseConfig(), time.Now)
	a.Start(ctx, nil)
	defer func() { _ = a.Release(context.Background()) }()
	awaitLease(t, "pod-a holds", 5*time.Second, a.Holding)
	time.Sleep(100 * time.Millisecond) // past the acquisition's own renewal, a second from the next

	set := time.Now()
	a.SetReceiving(a.Status().Term)
	written := awaitLease(t, "the record says receiving", leaseRenewEvery, func() bool {
		record, _ := readLease(t, kv)
		return record.Receiving
	})
	if took := written.Sub(set); took > leaseRenewEvery/2 {
		t.Fatalf("receiving written %s after SetReceiving, want at once rather than at the next renewal", took)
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
