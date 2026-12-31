package main

import (
	"context"
	"regexp"
	"testing"
	"time"
)

// The holder's relay inbox lives as long as its lineage: a standby that takes a record of the boot
// that pulled on it keeps it, expired or released, and a take of an absent record draws a new one.
// A pod that does not hold the lease names the inbox of the last record it read whose holder pulled
// on it.
func TestTheLeaseKeepsItsRelayInboxAcrossEveryTake(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	c := testLease(kv, "pod-c", productionLeaseConfig(), clock.now)

	a.step()
	record, _ := readLease(t, kv)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(record.RelayInbox) || record.RelayInboxBoot != record.Boot {
		t.Fatalf("record taken from an absent one = %+v, want a relay inbox of 32 hex digits, of its own boot", record.leaseFields)
	}
	inbox := record.RelayInbox
	if status := a.Status(); status.RelayInbox != inbox {
		t.Fatalf("holder's status names relay inbox %q, want the record's %q", status.RelayInbox, inbox)
	}
	b.step()
	if status := b.Status(); status.RelayInbox != inbox {
		t.Fatalf("standby's status names relay inbox %q, want the holder's %q", status.RelayInbox, inbox)
	}

	clock.advance(leaseTTL)
	b.step()
	if !b.Holding() || b.Status().How != leaseTakenExpired {
		t.Fatalf("standby status after the ttl = %+v, want it holding over the expired record", b.Status())
	}
	record, _ = readLease(t, kv)
	if record.RelayInbox != inbox || record.RelayInboxBoot != record.Boot {
		t.Fatalf("record taken over as expired = %+v, want the lineage's relay inbox %q, of the new holder's boot", record.leaseFields, inbox)
	}
	if status := b.Status(); status.RelayInbox != inbox {
		t.Fatalf("new holder's status names relay inbox %q, want the lineage's %q", status.RelayInbox, inbox)
	}

	c.step()
	if err := b.Release(context.Background()); err != nil {
		t.Fatalf("release: %v", err)
	}
	clock.advance(leaseStandbyPoll)
	handedOver := clock.now()
	c.step()
	if !c.Holding() || c.Status().How != leaseTakenReleased {
		t.Fatalf("standby status after the release = %+v, want it holding over the released record", c.Status())
	}
	record, _ = readLease(t, kv)
	if record.RelayInbox != inbox || record.RelayInboxBoot != record.Boot {
		t.Fatalf("record taken over as released at %v = %+v, want the lineage's relay inbox %q, of the new holder's boot", handedOver, record.leaseFields, inbox)
	}
}

// A record whose holder did not pull on its relay inbox, as one an earlier build wrote over a
// record that named one, names no relay inbox to a standby, and its expired take draws a new one.
func TestARelayInboxItsHolderDidNotPullOnIsNotFollowed(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	const kept = "00112233445566778899aabbccddeeff"
	putLease(t, kv, `{"holder":"pod-x","boot":"0123456789abcdef","acquisition_id":"x","relay_inbox":"`+kept+
		`","relay_inbox_boot":"fedcba9876543210"}`)
	d := testLease(kv, "pod-d", productionLeaseConfig(), clock.now)
	d.step()
	if status := d.Status(); d.Holding() || status.RelayInbox != "" {
		t.Fatalf("standby's status = %+v, want no hold and no relay inbox: the record's holder did not pull on %q", status, kept)
	}
	clock.advance(leaseTTL)
	d.step()
	if !d.Holding() || d.Status().How != leaseTakenExpired {
		t.Fatalf("standby status after the ttl = %+v, want it holding over the expired record", d.Status())
	}
	record, _ := readLease(t, kv)
	if record.RelayInbox == kept || record.RelayInbox == "" {
		t.Fatalf("record taken over as expired = %+v, want a new relay inbox", record.leaseFields)
	}
}

// On a rollback, a pod of an earlier build takes the lease and keeps the record's relay inbox and
// relay_inbox_boot, which it does not know, but pulls on an inbox of its own: a standby of this build
// that followed the inbox stops following it once it reads that record.
func TestAStandbyStopsFollowingTheRelayInboxOnceAnEarlierBuildHoldsTheLease(t *testing.T) {
	t.Parallel()
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	b := testLease(kv, "pod-b", productionLeaseConfig(), clock.now)
	a.step()
	b.step()
	record, _ := readLease(t, kv)
	if status := b.Status(); status.RelayInbox == "" || status.RelayInbox != record.RelayInbox {
		t.Fatalf("standby's status names relay inbox %q, want the holder's %q", status.RelayInbox, record.RelayInbox)
	}
	clock.advance(leaseTTL)
	putLease(t, kv, `{"holder":"pod-x","boot":"0123456789abcdef","acquisition_id":"x","relay_inbox":"`+record.RelayInbox+
		`","relay_inbox_boot":"`+record.RelayInboxBoot+`"}`)
	b.step()
	if status := b.Status(); b.Holding() || status.RelayInbox != "" {
		t.Fatalf("standby's status after an earlier build's take = %+v, want no hold and no relay inbox: pod-x does not pull on %q", status, record.RelayInbox)
	}
}

// A release writes the record released only once the relays of the term it ends pull no more on
// the lineage's relay inbox, which the next holder keeps, or once leaseRelaysStopWait has passed.
func TestALeaseReleaseWaitsForItsRelaysBeforeItWritesTheRecordReleased(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		release func(*lease)
		stops   bool
	}{
		{name: "a graceful release", release: func(l *lease) { _ = l.Release(context.Background()) }, stops: true},
		{name: "a release as the receive connection is down", release: func(l *lease) { l.releaseReceiveLost(leaseReceiveLost) }, stops: true},
		{name: "a give-up", release: func(l *lease) { l.giveUp() }, stops: true},
		{name: "relays that do not stop", release: func(l *lease) { _ = l.Release(context.Background()) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
			a.step()
			if !a.Holding() {
				t.Fatalf("lease status = %+v, want it held", a.Status())
			}
			var asked, releasedWhenAsked bool
			a.awaitRelaysBeforeRelease(func(ctx context.Context) bool {
				asked = true
				record, _ := readLease(t, kv)
				releasedWhenAsked = record.Released
				if !row.stops {
					<-ctx.Done()
				}
				return row.stops
			})
			began := time.Now()
			row.release(a)
			took := time.Since(began)
			record, _ := readLease(t, kv)
			if !asked || releasedWhenAsked || !record.Released {
				t.Fatalf("relays asked %v, the record released when asked %v, released after %v; want them asked before the record was written released", asked, releasedWhenAsked, record.Released)
			}
			if !row.stops && (took < leaseRelaysStopWait || took > leaseRelaysStopWait+time.Second) {
				t.Fatalf("the release took %v with relays that did not stop, want it to wait %v for them and no more", took, leaseRelaysStopWait)
			}
		})
	}
}

// A release from the lease's loop gives its write listenerStateRequestWait from the end of the wait
// for the relays: a wait that took all of that bound still leaves the record written released.
func TestALeaseReleaseFromItsLoopWritesWithinABoundOfItsOwnAfterTheRelays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		release func(*lease)
	}{
		{name: "a release as the receive connection is down", release: func(l *lease) { l.releaseReceiveLost(leaseReceiveLost) }},
		{name: "a give-up", release: func(l *lease) { l.giveUp() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := leaseBucket(t)
			clock := newFakeLeaseClock()
			a := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
			a.step()
			if !a.Holding() {
				t.Fatalf("lease status = %+v, want it held", a.Status())
			}
			a.awaitRelaysBeforeRelease(func(ctx context.Context) bool {
				<-ctx.Done()
				time.Sleep(listenerStateRequestWait)
				return true
			})
			row.release(a)
			if record, _ := readLease(t, kv); !record.Released {
				t.Fatalf("record after a wait for the relays of %v = %+v, want it written released", leaseRelaysStopWait+listenerStateRequestWait, record.leaseFields)
			}
		})
	}
}
