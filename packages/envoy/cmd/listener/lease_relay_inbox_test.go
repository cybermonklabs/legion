package main

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
			var asked, releasedWhenAsked, fenced bool
			a.awaitRelaysBeforeRelease(func(ctx context.Context) bool {
				asked = true
				record, _ := readLease(t, kv)
				releasedWhenAsked = record.Released
				if !row.stops {
					<-ctx.Done()
				}
				return row.stops
			}, func() int {
				fenced = true
				return 0
			})
			began := time.Now()
			row.release(a)
			took := time.Since(began)
			record, _ := readLease(t, kv)
			if !asked || releasedWhenAsked || !record.Released {
				t.Fatalf("relays asked %v, the record released when asked %v, released after %v; want them asked before the record was written released", asked, releasedWhenAsked, record.Released)
			}
			if fenced == row.stops {
				t.Fatalf("relays that stopped %v had their pulls stopped %v, want them stopped only for relays that outlast the wait", row.stops, fenced)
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
			}, func() int { return 0 })
			row.release(a)
			if record, _ := readLease(t, kv); !record.Released {
				t.Fatalf("record after a wait for the relays of %v = %+v, want it written released", leaseRelaysStopWait+listenerStateRequestWait, record.leaseFields)
			}
		})
	}
}

func TestALeaseReleaseStopsThePullsOfRelaysThatOutlastTheWaitBeforeItWritesTheRecordReleased(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers := captureConsumers(t, url)
	const sessionID = "ses_release_fence"
	filters := []string{contracts.LegacyAgentSubject(sessionID)}
	ensured, err := consumers.Ensure(ctx, sessionID, filters, 0)
	if err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}
	inbox := relayInboxPrefix(consumers.NewInbox()) + "." + captureTestToken + "." + ensured.Name
	old, err := consumers.Pull(ctx, sessionID, ensured.Name, bus.PullInbox(inbox))
	if err != nil {
		t.Fatalf("pull as the old term's relay: %v", err)
	}
	t.Cleanup(old.Stop)
	waitForWaitingRequest(t, consumers, sessionID)

	kv := leaseBucket(t)
	a := testLease(kv, "pod-a", productionLeaseConfig(), newFakeLeaseClock().now)
	a.step()
	if !a.Holding() {
		t.Fatalf("lease status = %+v, want it held", a.Status())
	}
	relays := &sessionRelays{delivery: &sessionDelivery{consumers: consumers}}
	a.awaitRelaysBeforeRelease(func(ctx context.Context) bool {
		<-ctx.Done()
		return false
	}, relays.fenceRelays)
	if err := a.Release(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	if record, _ := readLease(t, kv); !record.Released {
		t.Fatalf("record after the release = %+v, want it written released", record.leaseFields)
	}
	ack, err := owner.JS().Publish(filters[0], []byte("after the release"))
	if err != nil {
		t.Fatalf("publish the session's message: %v", err)
	}
	quiet, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if msg, err := old.Next(quiet); err == nil {
		t.Fatalf("the old term's relay, still running past the wait for it, took the message stored at %d after the record was written released; want its pull stopped first", msg.StreamSeq)
	}
	if late, err := consumers.Pull(ctx, sessionID, ensured.Name, bus.PullInbox(inbox)); !errors.Is(err, bus.ErrSessionPullStopped) {
		if late != nil {
			late.Stop()
		}
		t.Fatalf("a pull the old term's relay began after the release = %v, want %v", err, bus.ErrSessionPullStopped)
	}
	next, err := captureConsumers(t, url).Pull(ctx, sessionID, ensured.Name, bus.PullInbox(inbox))
	if err != nil {
		t.Fatalf("pull as the next holder's relay: %v", err)
	}
	t.Cleanup(next.Stop)
	within, cancelWithin := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWithin()
	if msg, err := next.Next(within); err != nil || msg.StreamSeq != ack.Sequence {
		t.Fatalf("the next holder's relay took %d (%v), want the message stored at %d", msg.StreamSeq, err, ack.Sequence)
	}
}
