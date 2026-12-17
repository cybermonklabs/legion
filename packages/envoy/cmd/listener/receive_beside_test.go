package main

import (
	"context"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// besideRig is two pods of one machine on one server, each with session relays of its own (two
// relay rigs of the same machine, so both relay the one session the row registers): pod-a
// delivers without a lease, its relays following the term it receives on, and pod-b, made but not
// started, holds a lease whose relays wait as main's do (relayRestartWait). The session's stand-in
// answers no frame, so the frame pod-a's relay sent stays outstanding on the session's consumer,
// and a restart of that consumer by pod-b's relay sends it again, from pod-b, which the stand-in
// tells by the frame's reply subject (relayedFrame.listener).
type besideRig struct {
	a, b    *receiverRig
	url     string
	standIn *sessionStandIn
	// podA is the reply prefix of pod-a's relay, as the first frame named it.
	podA string
}

func startBesideRig(t *testing.T, machineID string) *besideRig {
	t.Helper()
	relaysA := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	// The receipt wait is longer than the row, so no relay pauses, and so forgets its frame.
	relaysA.relays.receiptWait = 10 * time.Minute
	a := startJoiningReceiverRig(t, relaysA.url, machineID, func(_ *receiverRig, options *durableReceiverOptions) {
		options.relays = relaysA.relays
	})
	a.awaitState(t, receiveActive, 10*time.Second)
	testwait.Eventually(t, "pod-a's relays to follow the term it receives on without a lease", func() bool {
		term, _ := relaysA.relays.currentTerm()
		return term != nil
	})
	sessionID := "ses_beside_" + id.New()
	standIn := startSessionStandIn(t, relaysA.url, sessionID, nil)
	relaysA.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, _ := relaysA.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	first := standIn.receive(t, 1)[0]
	if first.item.EventID != item.EventID {
		t.Fatalf("pod-a's relay sent %s first, want the stored %s", first.item.EventID, item.EventID)
	}

	relaysB := newRelayRigUnownedOn(t, relayRigClient(t, relaysA.url), relaysA.url, relayPauseFirst, relayPauseMax)
	relaysB.relays.receiptWait = 10 * time.Minute
	b := newReceiverRig(t, relaysA.url, machineID, "pod-b", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	options := b.receiver.durableReceiverOptions
	options.lease, options.relays = b.lease, relaysB.relays
	b.receiver = newDurableReceiver(options)
	relaysB.relays.formerSettle = func() time.Duration { return relayRestartWait(b.lease) }
	return &besideRig{a: a, b: b, url: relaysA.url, standIn: standIn, podA: first.listener()}
}

// startHolder starts pod-b's lease and receive loop, and returns when pod-b took the lease, once it
// receives beside pod-a's binding.
func (rig *besideRig) startHolder(t *testing.T) time.Time {
	t.Helper()
	rig.b.lease.Start(context.Background())
	rig.b.receiver.Start()
	if receiving := rig.b.logRecord(t, "durable receiving", 10*time.Second); receiving["settle"] != true {
		t.Fatalf("pod-b receives the durable %v, want a term that must settle", receiving)
	}
	rig.b.logRecord(t, "durable still push-bound by an earlier lease holder; receiving beside it", time.Second)
	return logRecordTime(t, rig.b.logRecord(t, "listener lease acquired", time.Second))
}

// holderFrame waits for the first frame pod-b's relay sends the session and returns when it arrived.
func (rig *besideRig) holderFrame(t *testing.T, within time.Duration) time.Time {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case frame := <-rig.standIn.frames:
			if frame.listener() != rig.podA {
				return frame.arrived
			}
		case <-deadline:
			t.Fatalf("pod-b's relay sent the session no frame within %s", within)
			return time.Time{}
		}
	}
}

// A lease holder whose term must settle - here one that took a dead holder's record - subscribes
// beside a push binding it finds rather than waiting it out (durableReceiver.serve), and that
// binding can be a pod that delivers without a lease, whose relays act on the session consumers
// until its join stands it by and for the hand-over bound that decision gives them
// (lease.handOverWait, durableReceiver.joinTerm). A relay of the holder that restarted a session's
// consumer at its ack floor meanwhile would create it again under the same name and send the
// frame the other pod's relay still holds a second time, beside that pod's relay. So the holder's
// relays wait, before their first restart, for that pod's standby mark and relayFormerSettle after
// they read it, or, with no mark, besideCap from the holder's acquisition (lease.BesideWait,
// relayRestartWait).
//
//   - The joining race: pod-a's join reads the dead holder's record, pod-b takes it while pod-a's
//     own take is held (heldTakeKV), and pod-a decides only once pod-b receives beside it and more
//     than besideCap less pod-a's hand-over bound has passed, a decision the cap alone does not
//     cover. pod-b's first frame of the session comes after pod-a's bound has ended, because pod-b
//     read pod-a's mark, and pod-a, whose first read found the dead holder, logs no
//     leaseJoinedBesideReceiverLine.
//   - The control, no pod standing by: pod-a never joins, so no mark comes, as beside a lost node's
//     lingering binding, and pod-b's relay restarts at its cap, not before and not much after.
//   - The configuration the grant rule excludes: pod-b holds the lease and receives beside pod-a
//     before pod-a's join reads the bucket, which no wait of pod-b's covers, and pod-a's decision
//     logs leaseJoinedBesideReceiverLine at ERROR (lease.StoodByForAnEarlierReceiver).
//
// Before, the holder's relays restarted each session's consumer as its term subscribed, while the
// pod beside it still relayed: the stand-in took pod-b's copy of the frame before pod-a decided.
func TestASettlingHolderBesideAPodWithoutALeaseRestartsItsRelaysOnlyOnceThatPodCannotAct(t *testing.T) {
	// Not parallel: its test leases lapse if one renewal is 300 ms late.
	t.Run("the joining race", func(t *testing.T) {
		const machineID = "box-beside-joining"
		rig := startBesideRig(t, machineID)
		putLeaseRecord(t, rig.url, machineID, deadHolderRecord)
		take := holdTake(t, rig.a)
		joinRigLease(rig.a)
		testwait.Receive(t, "pod-a's take of the dead holder's record", take.reached)
		acquired := rig.startHolder(t)
		// pod-a decides once its take is let go; held until here, its bound ends past pod-b's cap.
		late := rig.b.lease.besideCap() - rig.a.lease.handOverWait() + 100*time.Millisecond
		time.Sleep(time.Until(acquired.Add(late)))
		take.Release()
		decided := logRecordTime(t, rig.a.logRecord(t, leaseJoinedStandbyLine, 5*time.Second))
		bound := decided.Add(rig.a.lease.handOverWait())
		if !bound.After(acquired.Add(rig.b.lease.besideCap())) {
			t.Fatalf("pod-a's hand-over bound ends at %s, %s after pod-b's acquisition, inside pod-b's %s cap: the row would not need the mark",
				bound.Format(time.StampMilli), bound.Sub(acquired), rig.b.lease.besideCap())
		}
		sent := rig.holderFrame(t, 10*time.Second)
		if sent.Before(bound) {
			t.Fatalf("pod-b's relay sent the session its frame %s after pod-a decided, before pod-a's relays' %s hand-over bound ended: both pods acted on the session's consumer",
				sent.Sub(decided).Round(time.Millisecond), rig.a.lease.handOverWait())
		}
		rig.b.logRecord(t, "standby mark read: the pod beside this term's subscription stood by, so its relays restart session consumers relayFormerSettle from now", time.Second)
		if strings.Contains(rig.a.logs.String(), leaseJoinedBesideReceiverLine) {
			t.Fatalf("pod-a, whose join first read the dead holder's record, logged %q", leaseJoinedBesideReceiverLine)
		}
	})

	t.Run("no pod standing by", func(t *testing.T) {
		const machineID = "box-beside-never"
		rig := startBesideRig(t, machineID)
		putLeaseRecord(t, rig.url, machineID, deadHolderRecord)
		acquired := rig.startHolder(t)
		sent := rig.holderFrame(t, 10*time.Second)
		limit := rig.b.lease.besideCap()
		if after := sent.Sub(acquired); after < limit-20*time.Millisecond || after > limit+3*time.Second {
			t.Fatalf("pod-b's relay sent the session its frame %s after pod-b took the lease, want at its %s cap: nothing stood by beside it",
				after.Round(time.Millisecond), limit)
		}
	})

	t.Run("a holder that received before the join read the bucket", func(t *testing.T) {
		const machineID = "box-beside-late"
		rig := startBesideRig(t, machineID)
		putLeaseRecord(t, rig.url, machineID, deadHolderRecord)
		rig.startHolder(t)
		rig.b.awaitRecord(t, "pod-b's, receiving", func(record leaseRecord) bool { return record.Holder == "pod-b" && record.Receiving })
		joinRigLease(rig.a)
		rig.a.logRecord(t, leaseJoinedStandbyLine, 5*time.Second)
		if record := rig.a.logRecord(t, leaseJoinedBesideReceiverLine, time.Second); record["level"] != "ERROR" || record["active_instance"] != "pod-b" {
			t.Fatalf("pod-a logged %v, want %q at ERROR naming pod-b", record, leaseJoinedBesideReceiverLine)
		}
	})
}
