package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	leaseTestMachine = "box-a"
	leaseTestKey     = "lease.listener-box-a"
)

// fakeLeaseClock is a monotonic clock a test moves by hand. Two leases sharing one run on one
// clock, as two pods whose clocks run at the same rate.
type fakeLeaseClock struct {
	mu sync.Mutex
	at time.Time
}

func newFakeLeaseClock() *fakeLeaseClock {
	return &fakeLeaseClock{at: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeLeaseClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeLeaseClock) advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// leaseBucket opens the listener state bucket on a JetStream account of the test's own.
func leaseBucket(t *testing.T) bus.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	kv, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	return kv
}

func testLease(kv bus.KeyValue, instance string, cfg leaseConfig, now func() time.Time) *lease {
	return newLease(kv, leaseTestMachine, instance, cfg, now, logging.NewWithWriter(leaseTestMachine, io.Discard), nil)
}

// setReceiveSignal gives l the receiver's signal (up) that Start gives a running lease, for a row
// that drives the lease's rounds itself (lease.step).
func setReceiveSignal(l *lease, up func() bool) {
	l.mu.Lock()
	l.receiveUp = up
	l.mu.Unlock()
}

// readLease reads the lease record as the bucket holds it.
func readLease(t *testing.T, kv bus.KeyValue) (leaseRecord, natsgo.KeyValueEntry) {
	t.Helper()
	entry, err := kv.Get(leaseTestKey)
	if err != nil {
		t.Fatalf("read the lease record: %v", err)
	}
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		t.Fatalf("decode the lease record %s: %v", entry.Value(), err)
	}
	return record, entry
}

// putLease writes leaseTestMachine's lease record as another pod would have, and returns its
// revision.
func putLease(t *testing.T, kv bus.KeyValue, record string) uint64 {
	t.Helper()
	return putMachineLease(t, kv, leaseTestMachine, record)
}

// putMachineLease writes machineID's lease record into kv as another pod would have left it, and
// returns its revision.
func putMachineLease(t *testing.T, kv bus.KeyValue, machineID, record string) uint64 {
	t.Helper()
	rev, err := kv.Put(bus.ListenerLeaseKey(machineID), []byte(record))
	if err != nil {
		t.Fatalf("write the lease record: %v", err)
	}
	return rev
}

// putHandBackMark writes machineID's clean-hand-back mark for the lease record released at
// revision, as a pod that stopped gracefully writes it (lease.MarkHandBack).
func putHandBackMark(t *testing.T, kv bus.KeyValue, machineID string, revision uint64) {
	t.Helper()
	durable := bus.ListenerDurable(machineID)
	value, err := json.Marshal(handBackMark{Instance: "pod-gone", Boot: "0011223344556677", Revision: revision})
	if err != nil {
		t.Fatalf("encode the hand-back mark: %v", err)
	}
	if _, err := kv.Put(bus.ListenerHandBackPrefix(durable)+strconv.FormatUint(revision, 10), value); err != nil {
		t.Fatalf("write the hand-back mark: %v", err)
	}
}

// drainChanges empties a lease's change signal and reports whether it held one.
func drainChanges(l *lease) bool {
	select {
	case <-l.Changes():
		return true
	default:
		return false
	}
}

func awaitLease(t *testing.T, what string, within time.Duration, cond func() bool) time.Time {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, within)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Now()
}

// A standby that finds no record takes the lease with Create, reports it taken from an absent
// record, and starts the machine's service at the server's timestamp of its acquiring write.
func TestLeaseTakesAnAbsentRecordAndStartsServiceSince(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	before := time.Now()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	a.SetDeliverSubject("_INBOX.listener-box-a")

	if wait := a.step(); wait != leaseRenewEvery {
		t.Fatalf("step after taking the lease waits %s, want the renewal interval %s", wait, leaseRenewEvery)
	}
	after := time.Now()
	status := a.Status()
	if !status.Holding || status.Term != 1 || status.How != leaseTakenAbsent || status.ActiveInstance != "pod-a" || status.Settle {
		t.Fatalf("status = %+v, want holding term 1 taken from an absent record by pod-a, not settling", status)
	}
	if !drainChanges(a) {
		t.Fatal("the acquisition signalled no change")
	}
	record, entry := readLease(t, kv)
	if record.Holder != "pod-a" || record.Released || record.DeliverSubject != "_INBOX.listener-box-a" || record.Unsettled || record.StaleBinding {
		t.Fatalf("record = %+v, want pod-a's unreleased record naming its deliver subject, neither unsettled nor with a stale binding", record.leaseFields)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(record.Boot) {
		t.Fatalf("boot = %q, want 16 hex digits", record.Boot)
	}
	// The acquiring write is followed at once by a renewal storing its timestamp, so the record's
	// own write is that renewal and service_since is the earlier write's time.
	if record.ServiceSince.IsZero() || !record.ServiceSince.Equal(record.AcquiredAt) || record.ServiceSince.After(entry.Created()) {
		t.Fatalf("service_since %v, acquired_at %v, record written %v: want service_since = acquired_at, the acquiring write's time",
			record.ServiceSince, record.AcquiredAt, entry.Created())
	}
	if record.ServiceSince.Before(before.Add(-time.Second)) || record.ServiceSince.After(after.Add(time.Second)) {
		t.Fatalf("service_since %v is not the server's time of a write made between %v and %v", record.ServiceSince, before, after)
	}
	if !status.ServiceSince.Equal(record.ServiceSince) {
		t.Fatalf("status service_since %v, record %v", status.ServiceSince, record.ServiceSince)
	}
}

// overwrittenTakeKV is the listener state bucket as a standby sees it when another pod's write
// lands on the key right after its Create, before it reads that write back.
type overwrittenTakeKV struct {
	natsgo.KeyValue
}

func (k overwrittenTakeKV) Create(key string, value []byte) (uint64, error) {
	revision, err := k.KeyValue.Create(key, value)
	if err == nil {
		_, err = k.KeyValue.Put(key, []byte(`{"holder":"pod-b","boot":"fedcba9876543210"}`))
	}
	return revision, err
}

// A take whose read back by key finds another revision than its write does not hold the lease:
// another pod wrote first. The standby reads the record again at once, and finds pod-b's.
func TestLeaseTakeOverwrittenBeforeItsReadBackIsNotHeld(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	a := testLease(bus.NewKeyValue(overwrittenTakeKV{KeyValue: kv.Legacy()}, kv.WatchHandle(), kv.Streams()), "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)
	if wait := a.step(); wait != 0 {
		t.Fatalf("step after an overwritten take waits %s, want 0: read the record again at once", wait)
	}
	if status := a.Status(); status.Holding || status.Term != 0 {
		t.Fatalf("status = %+v, want not holding, no term", status)
	}
	if drainChanges(a) {
		t.Fatal("the overwritten take signalled a change")
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" {
		t.Fatalf("record = %+v, want pod-b's write", record.leaseFields)
	}
}

// laggingCopyKV is the listener state bucket as a copy one write behind the stream's leader
// answers it: the first write through it lands at the leader, and the lags reads after that write
// answer what the key held before it, no record for a key it created. Production reads each key
// with a direct get, which any copy of a bucket of ENVOY_NATS_REPLICAS copies may answer
// (bus.KeyValue.Get). Every later write and read goes to the bucket as it is.
type laggingCopyKV struct {
	natsgo.KeyValue
	mu      sync.Mutex
	lags    int
	written bool
	behind  int
	before  natsgo.KeyValueEntry
	stale   int
}

func (k *laggingCopyKV) Create(key string, value []byte) (uint64, error) {
	return k.write(key, func() (uint64, error) { return k.KeyValue.Create(key, value) })
}

func (k *laggingCopyKV) Update(key string, value []byte, last uint64) (uint64, error) {
	return k.write(key, func() (uint64, error) { return k.KeyValue.Update(key, value, last) })
}

func (k *laggingCopyKV) write(key string, write func() (uint64, error)) (uint64, error) {
	before, _ := k.KeyValue.Get(key)
	revision, err := write()
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil && !k.written {
		k.written, k.behind, k.before = true, k.lags, before
	}
	return revision, err
}

func (k *laggingCopyKV) Get(key string) (natsgo.KeyValueEntry, error) {
	k.mu.Lock()
	if k.behind > 0 {
		k.behind--
		k.stale++
		before := k.before
		k.mu.Unlock()
		if before == nil {
			return nil, natsgo.ErrKeyNotFound
		}
		return before, nil
	}
	k.mu.Unlock()
	return k.KeyValue.Get(key)
}

// staleReads is how many reads the copy answered from before its first write.
func (k *laggingCopyKV) staleReads() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.stale
}

// A take whose read back comes from a copy one write behind the leader holds the lease: once its
// compare-and-set has landed at a revision, every later write has a higher one, so a read of a
// lower revision, or of no record just after this pod's create, is a copy that has not caught up,
// and the take reads again. Before, each such read counted the take lost: the standby read the
// record again, found its own write, and waited the whole ttl to take it as an expired record,
// with a settle hold after it, two misses past the 10 s and 15 s bounds of a take-over.
func TestALeaseTakeWhoseReadBackLagsHoldsTheLease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		released bool
		how      leaseAcquisition
	}{
		{name: "no record just after its create", how: leaseTakenAbsent},
		{name: "a lower revision just after its update", released: true, how: leaseTakenReleased},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			if row.released {
				putLease(t, kv, `{"holder":"pod-b","boot":"fedcba9876543210","released":true}`)
			}
			lagging := &laggingCopyKV{KeyValue: kv.Legacy(), lags: 2}
			a := testLease(bus.NewKeyValue(lagging, kv.WatchHandle(), kv.Streams()), "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)

			if wait := a.step(); wait != leaseRenewEvery {
				t.Fatalf("step after a take whose read back lagged waits %s, want the renewal interval %s", wait, leaseRenewEvery)
			}
			if status := a.Status(); !status.Holding || status.Term != 1 || status.How != row.how {
				t.Fatalf("status = %+v, want holding term 1, taken from %s", status, row.how)
			}
			if stale := lagging.staleReads(); stale != 2 {
				t.Fatalf("the copy answered %d reads from before the take, want 2: the row's lag never reached the take", stale)
			}
			if record, _ := readLease(t, kv); record.Holder != "pod-a" || record.Released {
				t.Fatalf("record = %+v, want pod-a's unreleased record", record.leaseFields)
			}
		})
	}
}

// A take whose read back is still behind at readBack's last read is not held, and the standby reads
// the record again a standby poll later. A read at once would come from the same lagging copy, find
// the record from before the take, write over it, lose the compare-and-set to its own take, and go
// round again with no wait for as long as the copy lags. Before, the round after such a take came at
// once.
func TestALeaseTakeWhoseReadBackStaysBehindReadsAgainAfterAStandbyPoll(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		released bool
	}{
		{name: "no record after its create"},
		{name: "a lower revision after its update", released: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			if row.released {
				putLease(t, kv, `{"holder":"pod-b","boot":"fedcba9876543210","released":true}`)
			}
			lagging := &laggingCopyKV{KeyValue: kv.Legacy(), lags: leaseReadBackTries}
			a := testLease(bus.NewKeyValue(lagging, kv.WatchHandle(), kv.Streams()), "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)

			if wait := a.step(); wait != leaseStandbyPoll {
				t.Fatalf("step after a take whose read back stayed behind waits %s, want the standby poll %s", wait, leaseStandbyPoll)
			}
			if status := a.Status(); status.Holding || status.Term != 0 {
				t.Fatalf("status = %+v, want not holding, no term", status)
			}
			if stale := lagging.staleReads(); stale != leaseReadBackTries {
				t.Fatalf("the copy answered %d reads from before the take, want %d: the row's lag never outlasted the read back", stale, leaseReadBackTries)
			}
		})
	}
}

// failingRenewalKV is the listener state bucket whose writes, once fail is set, each run on stall
// and then fail as a request no answer came to does: a renewal that hangs and times out.
type failingRenewalKV struct {
	natsgo.KeyValue
	fail  atomic.Bool
	stall func()
}

func (k *failingRenewalKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if k.fail.Load() {
		k.stall()
		return 0, natsgo.ErrTimeout
	}
	return k.KeyValue.Update(key, value, last)
}

// A renewal that fails once the holder's validity has run out during it is followed by the next
// round at once, which signals the lapse, so the receive loop ends the term then rather than a
// renewal interval later; once the lapse is signalled the rounds come every renewal interval, not
// in a loop. Before, the round after such a failure waited a whole renewal interval.
func TestALeaseRenewalThatFailsPastItsValiditySignalsTheLapseAtOnce(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	failing := &failingRenewalKV{KeyValue: kv.Legacy(), stall: func() { clock.advance(leaseTTL) }}
	a := testLease(bus.NewKeyValue(failing, kv.WatchHandle(), kv.Streams()), "pod-a", productionLeaseConfig(), clock.now)
	a.step()
	drainChanges(a)

	failing.fail.Store(true)
	clock.advance(leaseRenewEvery)
	if wait := a.step(); wait != 0 {
		t.Fatalf("the round after a renewal that failed past the validity waits %s, want 0: the lapse is signalled at the next round", wait)
	}
	if wait := a.step(); wait != leaseRenewEvery || !drainChanges(a) || a.Holding() {
		t.Fatalf("the next round waits %s, holding %v; want the lapse signalled, no hold, and the renewal interval after it", wait, a.Holding())
	}
	if wait := a.step(); wait != leaseRenewEvery {
		t.Fatalf("a round after the lapse was signalled waits %s, want the renewal interval %s", wait, leaseRenewEvery)
	}
}

// heldReleaseKV is the listener state bucket whose next write, once armed, waits for letGo after
// closing started: a release write the test holds in flight.
type heldReleaseKV struct {
	natsgo.KeyValue
	armed   atomic.Bool
	started chan struct{}
	letGo   chan struct{}
}

func (k *heldReleaseKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if k.armed.CompareAndSwap(true, false) {
		close(k.started)
		<-k.letGo
	}
	return k.KeyValue.Update(key, value, last)
}

// A release signals the change before its write goes out, as it ends the hold before it: the
// receive loop ends the term while the write is in flight, so the relays the term runs stop then,
// not once a slow write returns. Both releases do it: the graceful stop's (Release) and the one a
// receive connection down for the bound makes (releaseReceiveLost). Before, each signalled after
// the write.
func TestALeaseReleaseSignalsTheChangeBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		graceful bool
	}{
		{name: "a graceful stop", graceful: true},
		{name: "a receive connection down for the bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			held := &heldReleaseKV{KeyValue: kv.Legacy(), started: make(chan struct{}), letGo: make(chan struct{})}
			a := testLease(bus.NewKeyValue(held, kv.WatchHandle(), kv.Streams()), "pod-a", productionLeaseConfig(), clock.now)
			a.step()
			drainChanges(a)
			released := make(chan struct{})
			if row.graceful {
				held.armed.Store(true)
				go func() { defer close(released); _ = a.Release(context.Background()) }()
			} else {
				// The round that first reads the connection down renews; the next, at the bound,
				// releases, and that release's write is the one held.
				setReceiveSignal(a, func() bool { return false })
				a.step()
				clock.advance(leaseReceiveLost)
				held.armed.Store(true)
				go func() { defer close(released); a.step() }()
			}
			awaitLease(t, "the release's write to be in flight", 5*time.Second, func() bool {
				select {
				case <-held.started:
					return true
				default:
					return false
				}
			})
			signalled := drainChanges(a)
			close(held.letGo)
			<-released
			if !signalled || a.Holding() {
				t.Fatalf("with the release's write in flight the lease signalled %v, holding %v; want the change signalled and no hold", signalled, a.Holding())
			}
			if record, _ := readLease(t, kv); !record.Released {
				t.Fatalf("record = %+v, want it released once the write went out", record.leaseFields)
			}
		})
	}
}

// A standby takes an unreleased record nobody renews only once the revision it saw has stayed
// unchanged for a full ttl on its own clock, and reports it taken over an expired record, a term
// that must settle, which its acquiring write marks unsettled.
func TestLeaseStandbyTakesAnUnreleasedRecordOnlyAfterTheTTL(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()

	firstSeen := clock.now()
	if wait := b.step(); wait != leaseStandbyPoll || b.Holding() {
		t.Fatalf("standby's first poll waits %s holding %v, want the poll interval and no hold", wait, b.Holding())
	}
	if active := b.Status().ActiveInstance; active != "pod-a" {
		t.Fatalf("standby names active instance %q, want pod-a", active)
	}
	for clock.now().Sub(firstSeen) < leaseTTL {
		b.step()
		if b.Holding() {
			t.Fatalf("standby took the lease %s after first seeing the record, before the ttl %s", clock.now().Sub(firstSeen), leaseTTL)
		}
		clock.advance(leaseStandbyPoll)
	}
	b.step()
	status := b.Status()
	if !status.Holding || status.How != leaseTakenExpired || status.ActiveInstance != "pod-b" || !status.Settle {
		t.Fatalf("status at the ttl = %+v, want pod-b holding over an expired record, a term that must settle", status)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || !record.Unsettled {
		t.Fatalf("record = %+v, want pod-b's, unsettled", record.leaseFields)
	}
}

// A holder that renews keeps the lease however long a standby polls.
func TestLeaseRenewalKeepsTheLease(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	_, first := readLease(t, kv)
	for elapsed := time.Duration(0); elapsed < 3*leaseTTL; elapsed += leaseStandbyPoll {
		if elapsed%leaseRenewEvery == 0 {
			a.step()
		}
		b.step()
		if !a.Holding() || b.Holding() {
			t.Fatalf("at %s: holder holding %v, standby holding %v; want the holder alone", elapsed, a.Holding(), b.Holding())
		}
		clock.advance(leaseStandbyPoll)
	}
	if term := a.Status().Term; term != 1 {
		t.Fatalf("holder's term = %d after renewing, want 1", term)
	}
	if _, last := readLease(t, kv); last.Revision() <= first.Revision() {
		t.Fatalf("record revision %d after renewals, want past %d", last.Revision(), first.Revision())
	}
}

// A holder whose renewal finds another pod's record (a compare-and-swap conflict) steps down,
// signals the loss, and polls as a standby naming the new holder.
func TestLeaseHolderStepsDownOnACASConflict(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	drainChanges(a)
	b.step()
	clock.advance(leaseTTL)
	b.step()
	if !b.Holding() {
		t.Fatal("standby did not take the record the holder stopped renewing")
	}

	if wait := a.step(); wait != 0 || a.Holding() {
		t.Fatalf("old holder's renewal waits %s holding %v, want it to step down and poll at once", wait, a.Holding())
	}
	if !drainChanges(a) {
		t.Fatal("stepping down signalled no change")
	}
	a.step()
	if status := a.Status(); status.Holding || status.ActiveInstance != "pod-b" {
		t.Fatalf("old holder's status = %+v, want a standby naming pod-b", status)
	}
	if !b.Holding() {
		t.Fatal("the new holder lost the lease to the old holder's renewal")
	}
}

// A renewal that landed on the server while its reply was lost leaves the record at a revision the
// holder does not know. The holder's next renewal conflicts with its own write: it must keep the
// lease, not step down and take it back as an expired record a TTL later.
func TestLeaseRenewalWhoseReplyWasLostKeepsTheLease(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	a.step()
	drainChanges(a)
	entry, err := kv.Get(a.key)
	if err != nil {
		t.Fatal(err)
	}
	// The lost renewal: the holder's own record written again, one revision past the holder's.
	if _, err := kv.Update(a.key, entry.Value(), entry.Revision()); err != nil {
		t.Fatal(err)
	}
	term := a.Status().Term
	clock.advance(leaseRenewEvery)
	if wait := a.step(); wait != 0 || !a.Holding() {
		t.Fatalf("conflicting renewal waits %s holding %v, want an immediate renewal at the record's revision, still holding", wait, a.Holding())
	}
	a.step()
	if status := a.Status(); !status.Holding || status.Term != term {
		t.Fatalf("status after the lost reply = %+v, want the same term %d still held", status, term)
	}
	if drainChanges(a) {
		t.Fatal("a renewal whose reply was lost signalled a change: the receive loop would drop and resubscribe")
	}
}

// A release with nothing handed back (no Unsettle: a holder stopped before it subscribed) marks
// the record released; a standby's next poll takes it at once, with no TTL wait, reports it taken
// from a released record, and keeps the machine's service_since.
func TestLeaseReleasedRecordIsTakenAtTheNextPollKeepingServiceSince(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	since := a.Status().ServiceSince
	b.step()
	drainChanges(a)

	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if a.Holding() || !drainChanges(a) {
		t.Fatalf("after release: holding %v, want no hold and a change signalled", a.Holding())
	}
	record, _ := readLease(t, kv)
	if !record.Released || record.Holder != "pod-a" || !record.ServiceSince.Equal(since) {
		t.Fatalf("released record = %+v, want pod-a's record marked released keeping service_since %v", record.leaseFields, since)
	}
	if active := a.Status().ActiveInstance; active != "" {
		t.Fatalf("released lease names active instance %q, want none", active)
	}

	b.step() // the same instant: no time passes, let alone a ttl
	status := b.Status()
	if !status.Holding || status.How != leaseTakenReleased || status.Settle {
		t.Fatalf("standby status after the release = %+v, want holding, taken from a released record, not settling", status)
	}
	if !status.ServiceSince.Equal(since) {
		t.Fatalf("service_since after a graceful hand-over = %v, want the released record's %v", status.ServiceSince, since)
	}
	if record, _ := readLease(t, kv); record.Holder != "pod-b" || record.Released || !record.ServiceSince.Equal(since) {
		t.Fatalf("record = %+v, want pod-b's unreleased record keeping service_since %v", record.leaseFields, since)
	}
}

// A Release whose context has already ended writes the release all the same once the lease's loop
// has stopped: the receiver's own stop calls Release again with the shutdown context a graceful
// stop can have overrun (durableReceiver.Stop, after the hand-back's own release timed out at
// handBackReleaseWait), and a record left unreleased is taken only once its TTL runs out, with
// the ack wait's cap - a graceful stop delivering like a hard one. The rule: a loop that has
// already stopped is read again once ctx has ended (closedWithin selects over done
// and ctx, then reads done again), so a stop that did everything it owed writes the release
// whatever its context says, where the select alone would leave it to Go's pick between two ready
// channels.
func TestLeaseReleaseWritesWithAnExpiredContextAfterTheLoopStopped(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	// Both channels are closed at every call, so a select over the two would take the context's
	// branch about half the time; 50 runs make that certain.
	for run := range 50 {
		l := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
		ctx, stop := context.WithCancel(context.Background())
		l.Start(ctx, nil)
		awaitLease(t, "pod-a to hold the lease", 5*time.Second, l.Holding)
		stop()
		<-l.done
		expired, cancel := context.WithCancel(context.Background())
		cancel()

		if err := l.Release(expired); err != nil {
			t.Fatalf("release %d with an expired context: %v", run+1, err)
		}
		record, _ := readLease(t, kv)
		if !record.Released || record.Holder != "pod-a" {
			t.Fatalf("release %d with an expired context left the record %+v, want it marked released", run+1, record.leaseFields)
		}
	}
}

// stalledRenewKV is the listener state bucket with one renewal held: once the test arms it, the
// next write of the lease record blocks until the test lets it go, as a bucket call that hangs
// past a release's bound does. Every later write lands, so the release that follows the held
// renewal writes the record.
type stalledRenewKV struct {
	natsgo.KeyValue
	armed  atomic.Bool
	held   chan struct{}
	letGo  chan struct{}
	stalls sync.Once
	lets   sync.Once
}

func newStalledRenewKV(kv natsgo.KeyValue) *stalledRenewKV {
	return &stalledRenewKV{KeyValue: kv, held: make(chan struct{}), letGo: make(chan struct{})}
}

func (k *stalledRenewKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	if k.armed.CompareAndSwap(true, false) {
		k.stalls.Do(func() { close(k.held) })
		<-k.letGo
	}
	return k.KeyValue.Update(key, value, revision)
}

// release lets the held renewal go on. It is once-guarded so a row can register it with
// t.Cleanup and still let the renewal go by hand, as heldTakeKV's Release does: a row that fails
// before it lets the renewal go would otherwise leave the lease loop blocked on it forever.
func (k *stalledRenewKV) release() { k.lets.Do(func() { close(k.letGo) }) }

// A Release the lease's loop outlasts records the term's ack-wait debt before it gives up, so the
// release that lands later writes ack_wait_owed, and that release is vouched for by no mark: a
// graceful stop whose first release timed out (durableReceiver.handBack) has let go of the
// deliver subject by the time the second one writes the record. A standby that takes it moments
// later must hold for an ack wait, which both the debt on the record and the missing mark say.
func TestLeaseAReleaseThatTimedOutLeavesTheTermOwingTheAckWait(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	// The clock never moves, so the term's validity never runs out: the debt this row is about is
	// the timed-out release's, not a lapse's.
	stalled := newStalledRenewKV(kv.Legacy())
	t.Cleanup(stalled.release)
	a := testLease(bus.NewKeyValue(stalled, kv.WatchHandle(), kv.Streams()), "pod-a", testLeaseTiming(), clock.now)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	a.Start(ctx, nil)
	awaitLease(t, "pod-a to hold the lease", 5*time.Second, a.Holding)
	// A term that settled and then handed its messages back on a graceful stop: unsettled, owing
	// its successor nothing of its own.
	status := a.Status()
	a.Settled(status.Term)
	a.Unsettle(status.Term)

	stalled.armed.Store(true)
	select {
	case <-stalled.held:
	case <-time.After(5 * time.Second):
		t.Fatal("no renewal was held within 5s")
	}
	releaseCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	err := a.Release(releaseCtx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("release while the loop is held = %v, want the context's deadline", err)
	}
	// Where the stop asks to mark the hand-back: its linger has ended and its drain is done, and
	// this release wrote no record, so there is nothing to vouch for.
	if marked, err := a.MarkHandBack(context.Background()); marked || err != nil {
		t.Fatalf("the stop whose release timed out marked the hand-back %v (%v), want none: no record of its own was written", marked, err)
	}
	stalled.release()
	<-a.done
	if err := a.Release(context.Background()); err != nil {
		t.Fatalf("release after the loop stopped: %v", err)
	}

	record, _ := readLease(t, kv)
	if !record.Released || !record.Unsettled || !record.AckWaitOwed {
		t.Fatalf("record after a release that timed out = %+v, want released, unsettled and owing an ack wait", record.leaseFields)
	}
	b := testLease(kv, "pod-b", testLeaseTiming(), clock.now)
	b.step()
	next := b.Status()
	if !next.Holding || next.How != leaseTakenReleased || !next.Settle || next.HandBack() {
		t.Fatalf("pod-b status = %+v, want held from a released record, settling, no hand-back candidate: the release carried the term's debt", next)
	}
}

// A release an earlier term made vouches for nothing. A pod that gives the lease up writes a
// released record, takes that record back when no other pod has, and is stopped later with a
// release its lease loop outlasts: that stop wrote no record of its own, so it marks no
// hand-back, and the revision the give-up wrote keeps no mark either. A mark there would say a
// hand-over went through that this stop never made.
func TestLeaseAStopMarksNoHandBackForTheRevisionAnEarlierGiveUpReleased(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	// The clock moves only to pass the two standby polls a give-up keeps its own released
	// revision for another pod, so the term's validity never runs out.
	stalled := newStalledRenewKV(kv.Legacy())
	t.Cleanup(stalled.release)
	a := testLease(bus.NewKeyValue(stalled, kv.WatchHandle(), kv.Streams()), "pod-a", testLeaseTiming(), clock.now)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	a.Start(ctx, nil)
	awaitLease(t, "pod-a to hold the lease", 5*time.Second, a.Holding)

	first := a.Status().Term
	a.GiveUp(first)
	// Wait for the released record to land, not just for Holding to clear. Holding turns false as
	// soon as the give-up clears held, before the release write's round trip; advancing the clock
	// in that window would freeze givenUpAt at the advanced time and the pod would never retake.
	awaitLease(t, "pod-a's give-up to write its released record", 5*time.Second, func() bool {
		record, _ := readLease(t, kv)
		return record.Released && !a.Holding()
	})
	// Advance the clock inside the retake condition, so the standby poll always sees a clock past
	// the two polls a give-up keeps its own revision for, however the loop and this wait interleave.
	awaitLease(t, "pod-a to take the lease back", 5*time.Second, func() bool {
		clock.advance(testLeaseTiming().standbyPoll)
		return a.Holding()
	})
	if again := a.Status().Term; again == first {
		t.Fatalf("pod-a's term after it took the lease back = %d, want one of its own", again)
	}

	// A graceful stop of that second term, whose release the lease's loop outlasts: it writes no
	// record, so this term released none for a mark to vouch for.
	stalled.armed.Store(true)
	select {
	case <-stalled.held:
	case <-time.After(5 * time.Second):
		t.Fatal("no renewal was held within 5s")
	}
	releaseCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	err := a.Release(releaseCtx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("release while the loop is held = %v, want the context's deadline", err)
	}
	if marked, err := a.MarkHandBack(context.Background()); marked || err != nil {
		t.Fatalf("the stop marked the hand-back %v (%v), want none: the term it stopped released no record", marked, err)
	}
	stalled.release()
	<-a.done
}

// A pod's relays may nak what they held on a session's consumer until another pod
// may act on that consumer (lease.UntilHandedOver). While the pod holds its term that is the loss
// deadline. Once the pod released the term itself, by a graceful stop's release or for a receive
// connection that is down, it is the wait every pod that takes a released record keeps before its
// relays restart a session's consumer (relayFormerSettle, 1 s, lease.FormerSettleWait), counted
// from the release, which comes before the take, and shortened for clock rates as the loss
// deadline is, by (ttl - margin) / ttl: 1 s x 4 s / 5 s = 800 ms. It never runs past the loss
// deadline the release cut. Once another pod took the record, or the term lapsed, it is gone at
// once, since a pod takes such a record with no wait at all.
func TestALeaseHandsOverUntilAnotherPodMayActOnASessionsConsumer(t *testing.T) {
	t.Parallel()
	// take has a pod take the lease on production timing and a fake clock: its validity runs to
	// its acquisition + ttl - margin, 4 s.
	take := func(t *testing.T) (*lease, bus.KeyValue, *fakeLeaseClock, uint64) {
		t.Helper()
		kv := leaseBucket(t)
		clock := newFakeLeaseClock()
		l := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
		l.step()
		status := l.Status()
		if !status.Holding {
			t.Fatalf("pod-a did not take the lease: %+v", status)
		}
		return l, kv, clock, status.Term
	}
	requireLeft := func(t *testing.T, l *lease, term uint64, what string, want time.Duration) {
		t.Helper()
		if got := l.UntilHandedOver(term); got != want {
			t.Fatalf("%s: UntilHandedOver = %s, want %s", what, got, want)
		}
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		l, _, clock, term := take(t)
		requireLeft(t, l, term, "at the acquisition", 4*time.Second)
		clock.advance(3 * time.Second)
		requireLeft(t, l, term, "3 s on", time.Second)
	})
	t.Run("released by a graceful stop", func(t *testing.T) {
		t.Parallel()
		l, _, clock, term := take(t)
		clock.advance(time.Second)
		if err := l.Release(context.Background()); err != nil {
			t.Fatalf("release: %v", err)
		}
		if left := l.UntilLoss(term); left != 0 {
			t.Fatalf("UntilLoss after the release = %s, want 0: no new act on a session's consumer starts after it", left)
		}
		requireLeft(t, l, term, "at the release", 800*time.Millisecond)
		clock.advance(799 * time.Millisecond)
		requireLeft(t, l, term, "799 ms after the release", time.Millisecond)
		clock.advance(time.Millisecond)
		requireLeft(t, l, term, "800 ms after the release", 0)
	})
	t.Run("released 300 ms before its loss deadline", func(t *testing.T) {
		t.Parallel()
		l, _, clock, term := take(t)
		clock.advance(3700 * time.Millisecond)
		if err := l.Release(context.Background()); err != nil {
			t.Fatalf("release: %v", err)
		}
		requireLeft(t, l, term, "at the release", 300*time.Millisecond)
	})
	t.Run("released for a lost receive connection", func(t *testing.T) {
		t.Parallel()
		l, kv, clock, term := take(t)
		var up atomic.Bool
		setReceiveSignal(l, up.Load)
		// The round that first reads the connection down renews and starts timing it; the round
		// leaseReceiveLost later releases the record.
		l.step()
		clock.advance(leaseReceiveLost)
		l.step()
		if record, _ := readLease(t, kv); !record.Released {
			t.Fatalf("record after the receive connection was down for %s = %+v, want released", leaseReceiveLost, record.leaseFields)
		}
		requireLeft(t, l, term, "at the release", 800*time.Millisecond)
	})
	t.Run("stepped down", func(t *testing.T) {
		t.Parallel()
		l, kv, _, term := take(t)
		if !stepLeaseDown(t, kv, l) {
			t.Fatal("pod-a still holds the lease after pod-d wrote the record")
		}
		requireLeft(t, l, term, "after the step-down", 0)
	})
	t.Run("lapsed", func(t *testing.T) {
		t.Parallel()
		l, _, clock, term := take(t)
		clock.advance(5 * time.Second)
		requireLeft(t, l, term, "past the validity", 0)
		if err := l.Release(context.Background()); err != nil {
			t.Fatalf("release: %v", err)
		}
		requireLeft(t, l, term, "after the lapsed term's release", 0)
	})
}
