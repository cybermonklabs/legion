package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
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
	a.Subscribed(status.Term)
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
// the record owing the ack wait; so does one whose record says subscribed, since subscribed
// says nothing of what is in hand; and only Settled, which the hold's end calls - on
// the durable's count or on the hand-back's mark - clears it.
func TestLeaseEverySettlingTermOwesTheAckWaitUntilItsHoldEnds(t *testing.T) {
	t.Parallel()
	clock := newFakeLeaseClock()
	for _, row := range []struct {
		name       string
		subscribed bool
		settled    bool
		owed       bool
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
			if row.subscribed {
				a.Subscribed(status.Term)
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
	a.Settled(status.Term)
	a.Subscribed(status.Term)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Unsettled || record.AckWaitOwed {
		t.Fatalf("record of a settled term = %+v, want neither flag", record.leaseFields)
	}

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
			replaced := putLease(t, kv, row.record)
			if row.after > 0 {
				_, entry := readLease(t, kv)
				testwait.WithinPolling(t, row.after+time.Second, testwait.Poll, "the server's released record to age past the linger floor", func() bool {
					return time.Since(entry.Created()) >= row.after
				})
			}
			a := testLease(kv, "pod-a", productionLeaseConfig(), time.Now)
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

// subscribed is written false by every acquiring write, set by Subscribed once the holder's
// subscription is up and kept by every renewal and by the release; Drained clears it once the
// subscription is gone. A graceful stop that hands messages back marks its term unsettled
// (Unsettle), so its release carries unsettled and the next holder's term settles beside the
// binding the release still names. A call for a term that is no longer current changes nothing.
// Successor tells the pod that released whether another pod has taken the record and whether
// that holder is subscribed.
func TestLeaseSubscribedIsWrittenAndAGracefulReleaseCarriesUnsettled(t *testing.T) {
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
	if record, _ := readLease(t, kv); record.Holder != "pod-a" || record.Subscribed || record.Unsettled {
		t.Fatalf("record after pod-a's acquisition = %+v, want pod-a's, not subscribed, not unsettled", record.leaseFields)
	}
	a.Subscribed(status.Term - 1)
	clock.advance(leaseRenewEvery)
	a.step()
	if record, _ := readLease(t, kv); record.Subscribed {
		t.Fatalf("record after Subscribed for an earlier term = %+v, want not subscribed", record.leaseFields)
	}
	a.Subscribed(status.Term)
	for renewal := range 2 {
		clock.advance(leaseRenewEvery)
		a.step()
		if record, _ := readLease(t, kv); !record.Subscribed || record.Unsettled {
			t.Fatalf("record after renewal %d = %+v, want subscribed, not unsettled", renewal+1, record.leaseFields)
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
	if record, _ := readLease(t, kv); !record.Released || !record.Unsettled || !record.Subscribed {
		t.Fatalf("record after the graceful release = %+v, want released, unsettled, still subscribed until Drained", record.leaseFields)
	}
	if taken, subscribed, err := a.Successor(); err != nil || taken || subscribed {
		t.Fatalf("pod-a reads a successor taken %v, subscribed %v (%v) over its own released record, want none", taken, subscribed, err)
	}

	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling for the messages handed back", next)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.Unsettled || record.Subscribed || !record.StaleBinding {
		t.Fatalf("record after pod-b's acquisition = %+v, want pod-b's, unsettled, not subscribed, beside pod-a's binding", record.leaseFields)
	}
	if taken, subscribed, err := a.Successor(); err != nil || !taken || subscribed {
		t.Fatalf("pod-a reads a successor taken %v, subscribed %v (%v) before pod-b subscribed, want taken, not subscribed", taken, subscribed, err)
	}
	b.Subscribed(next.Term)
	clock.advance(leaseRenewEvery)
	b.step()
	if taken, subscribed, err := a.Successor(); err != nil || !taken || !subscribed {
		t.Fatalf("pod-a reads a successor taken %v, subscribed %v (%v) once pod-b's record says so, want taken and subscribed", taken, subscribed, err)
	}
	if taken, subscribed, err := b.Successor(); err != nil || taken || subscribed {
		t.Fatalf("pod-b reads a successor taken %v, subscribed %v (%v) over its own record, want none", taken, subscribed, err)
	}
}

// A running lease writes subscribed at once on Subscribed rather than at its next renewal, so a
// pod that stopped gracefully lets go of the deliver subject a renewal sooner.
func TestLeaseSubscribedIsWrittenAtOnce(t *testing.T) {
	kv := leaseBucket(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := productionLeaseConfig()
	cfg.renewEvery, cfg.ttl = time.Minute, 2*time.Minute
	a := testLease(kv, "pod-a", cfg, time.Now)
	status := a.Contend(ctx, nil)
	if !status.Holding {
		t.Fatalf("pod-a status = %+v, want the initial lease before starting the renewal loop", status)
	}
	_, before := readLease(t, kv)
	a.Start(ctx, nil)
	defer func() { _ = a.Release(context.Background()) }()
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the renewal loop's first write without subscribed", func() bool {
		record, entry := readLease(t, kv)
		return entry.Revision() > before.Revision() && !record.Subscribed
	})

	set := time.Now()
	a.Subscribed(status.Term)
	written := awaitLease(t, "the record says subscribed", leaseRenewEvery, func() bool {
		record, _ := readLease(t, kv)
		return record.Subscribed
	})
	if took := written.Sub(set); took > leaseRenewEvery/2 {
		t.Fatalf("subscribed written %s after Subscribed, want at once rather than at the next renewal", took)
	}
}

type releaseHeldUntilARead struct {
	jetstream.KeyValue
	wrote   atomic.Bool
	written chan struct{}
	proceed chan struct{}
	answer  func()
	ended   chan struct{}
}

func (k *releaseHeldUntilARead) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := k.KeyValue.Update(ctx, key, value, last)
	if k.wrote.CompareAndSwap(false, true) {
		close(k.written)
		<-k.proceed
	}
	return revision, err
}

func (k *releaseHeldUntilARead) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := k.KeyValue.Get(ctx, key)
	if k.wrote.Load() {
		k.answer()
		<-k.ended
	}
	return entry, err
}

func TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	a := testLease(kv, "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)
	a.step()
	if !a.Holding() {
		t.Fatalf("pod-a status = %+v, want held", a.Status())
	}
	_, taken := readLease(t, kv)
	held := &releaseHeldUntilARead{KeyValue: kv.WatchHandle(), written: make(chan struct{}), proceed: make(chan struct{}), ended: make(chan struct{})}
	held.answer = sync.OnceFunc(func() { close(held.proceed) })
	defer held.answer()
	a.mu.Lock()
	a.kv = bus.NewKeyValue(kv.Legacy(), held, kv.Streams())
	a.mu.Unlock()
	var first error
	go func() {
		first = a.Release(context.Background())
		close(held.ended)
	}()
	testwait.Receive(t, "the first release to have written its record", held.written)
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("the second release, during the first: %v", err)
	}
	held.answer()
	testwait.Receive(t, "the first release to return", held.ended)
	if first != nil {
		t.Fatalf("the first release: %v", first)
	}
	if record, entry := readLease(t, kv); !record.Released || entry.Revision() != taken.Revision()+1 {
		t.Fatalf("the record after two releases = %+v at revision %d, want released once, at revision %d", record.leaseFields, entry.Revision(), taken.Revision()+1)
	}
}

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

func remakeListenerState(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	if _, err := openListenerState(t.Context(), kv.Conn(), 1, listenerStateRequestWait); err != nil {
		t.Fatalf("make the listener state bucket again: %v", err)
	}
}

func TestLeaseAnAbsentRecordAfterTheBucketWasLostIsTakenAsOneThatMustSettle(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		settle bool
		lose   func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, a *lease) *lease
	}{
		{name: "the holder after its renewal found its record gone", settle: true, lose: func(t *testing.T, kv bus.KeyValue, clock *fakeLeaseClock, a *lease) *lease {
			b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
			b.step()
			until := a.Status().ValidUntil
			dropListenerState(t, kv)
			clock.advance(leaseRenewEvery)
			a.step()
			remakeListenerState(t, kv)
			b.step()
			clock.advance(until.Sub(clock.now()) - time.Nanosecond)
			a.step()
			b.step()
			if !a.Holding() || b.Holding() {
				t.Fatalf("just before the old validity ended: pod-a %+v, pod-b %+v", a.Status(), b.Status())
			}
			clock.advance(time.Nanosecond)
			if a.Holding() {
				t.Fatalf("pod-a still holds at the end of its validity: %+v", a.Status())
			}
			a.step()
			b.step()
			if b.Holding() {
				t.Fatalf("pod-b took the absent record before its full TTL: %+v", b.Status())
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

func deleteLease(t *testing.T, kv bus.KeyValue) {
	t.Helper()
	if err := kv.Delete(leaseTestKey); err != nil {
		t.Fatalf("delete the lease record: %v", err)
	}
}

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
			other := testLease(kv, "pod-c", productionLeaseConfig(), clock.now)
			other.step()
			until := b.Status().ValidUntil
			deleteLease(t, kv)
			other.step()
			clock.advance(until.Sub(clock.now()) - time.Nanosecond)
			b.step()
			other.step()
			if !b.Holding() || other.Holding() {
				t.Fatalf("just before the validity ended: pod-b %+v, pod-c %+v", b.Status(), other.Status())
			}
			clock.advance(time.Nanosecond)
			if b.Holding() {
				t.Fatalf("pod-b still holds at the end of its validity: %+v", b.Status())
			}
			b.step()
			other.step()
			if other.Holding() {
				t.Fatalf("pod-c took the absent record before its full TTL: %+v", other.Status())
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
