package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/nats-io/nats.go"
)

// One acquisition keeps its first qualifying read across later holder, unbound and missing
// answers. Publishing the next bind cannot mutate a judgment already committed by an older gain.
func TestABindKeepsItsFirstHolderReadUntilItSucceeds(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	holder := &bindEvidenceHolder{processStart: start}
	acquisition := holder.acquire()
	own := "own-deliver-subject"
	info := &nats.ConsumerInfo{PushBound: false, Created: start.Add(-time.Hour), Config: nats.ConsumerConfig{DeliverSubject: "first-holder"}}
	acquisition.read(info, start.Add(time.Second), own)
	info.PushBound, info.Config.DeliverSubject = true, own
	acquisition.read(info, start.Add(2*time.Second), own)
	if acquisition.held != nil {
		t.Fatal("an unbound answer or this client's own subscription became holder evidence")
	}
	info.Config.DeliverSubject = "first-holder"
	firstRead := start.Add(3 * time.Second)
	acquisition.read(info, firstRead, own)
	info.Config.DeliverSubject = "later-holder"
	info.Created = start.Add(4 * time.Second)
	acquisition.read(info, start.Add(5*time.Second), own)
	acquisition.readMissing(start.Add(6 * time.Second))
	if holder.acquire() != acquisition {
		t.Fatal("polling started a new acquisition before a bind succeeded")
	}
	acquisition.bound(own)
	evidence := holder.evidence()
	if evidence.heldBefore || evidence.holder == nil || evidence.holder.deliverSubject != "first-holder" || !evidence.holder.created.Equal(start.Add(-time.Hour)) || !evidence.holder.readAt.Equal(firstRead) || evidence.holder.source != bindReadConsumerInfo || !evidence.processStart.Equal(start) {
		t.Fatalf("published first bind evidence = %+v, holder %+v", evidence, evidence.holder)
	}
	judgment := judgeMove(false, evidence, bus.SessionConsumerStart{PriorCreated: start.Add(time.Second)})
	if judgment.kind != moveBinding {
		t.Errorf("a holder gain judged %q, want binding", judgment.kind)
	}
	if machine := judgeMove(true, evidence, bus.SessionConsumerStart{}); machine.kind != moveMachine {
		t.Errorf("machine mark lost precedence over holder evidence: %+v", machine)
	}
	next := holder.acquire()
	if next == acquisition || next.held != nil {
		t.Fatal("a successful acquisition leaked its holder into the next one")
	}
	next.bound(own)
	if rebound := holder.evidence(); !rebound.heldBefore || rebound.countsMove(start.Add(-time.Hour), 1) {
		t.Errorf("a same-process rebind counted a binding move: %+v", rebound)
	}
	if judgment.bind != evidence || judgment.kind != moveBinding || !judgment.consumerCreated.Equal(start.Add(time.Second)) || judgment.consumerDelivered != 0 || evidence.heldBefore || evidence.holder.deliverSubject != "first-holder" {
		t.Errorf("a later bind changed the first gain's committed judgment: %+v, bind %+v", judgment, judgment.bind)
	}
	withoutHolder := &bindEvidence{processStart: start}
	for _, row := range []struct {
		name    string
		created time.Time
		sent    uint64
		counted bool
	}{
		{name: "older undelivered", created: start.Add(-time.Second), counted: true},
		{name: "newer delivered", created: start.Add(time.Second), sent: 1, counted: true},
		{name: "newer undelivered", created: start.Add(time.Second)},
		{name: "no prior consumer"},
	} {
		if got := withoutHolder.countsMove(row.created, row.sent); got != row.counted {
			t.Errorf("%s counted %t, want %t", row.name, got, row.counted)
		}
	}
}

func TestAnAbandonedBindCannotChangeTheNextAcquisition(t *testing.T) {
	t.Parallel()
	holder := &bindEvidenceHolder{}
	stopped := holder.acquire()
	stopped.discard()
	next := holder.acquire()
	info := &nats.ConsumerInfo{PushBound: true, Config: nats.ConsumerConfig{DeliverSubject: "another-pod"}}
	stopped.read(info, time.Now(), "")
	stopped.bound("old-deliver-subject")
	if holder.holderEpoch() != 0 || holder.evidence() != nil || holder.acquire() != next {
		t.Fatal("the cancelled bind recorded a holder read or replaced the next acquisition")
	}
	next.bound("new-deliver-subject")
	if got := holder.evidence(); got == nil || got.acquisition != next.ordinal || got.deliverSubject != "new-deliver-subject" {
		t.Fatalf("the current bind did not record its evidence: %+v", got)
	}
}

// The acquisition's first holder read precedes the mark in both rows. Completing the bind must
// leave that later mark valid; a further holder read after the mark must invalidate it even though
// the acquisition already kept its first holder as evidence.
func TestAMoveMarkUsesHolderReadsAfterItNotBindCompletion(t *testing.T) {
	t.Parallel()
	for _, anotherRead := range []bool{false, true} {
		name := "only a holder read before the mark"
		if anotherRead {
			name = "another holder read after the mark"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holder := &bindEvidenceHolder{}
			acquisition := holder.acquire()
			info := &nats.ConsumerInfo{PushBound: true, Config: nats.ConsumerConfig{DeliverSubject: "another-process"}}
			acquisition.read(info, time.Now(), "this-process")
			marks := &relayMoveMarks{epoch: holder.holderEpoch}
			const sessionID = "ses_holder_read_order"
			mark := marks.set(sessionID)
			marks.stamp(sessionID, mark)
			if anotherRead {
				acquisition.read(info, time.Now(), "this-process")
			}
			acquisition.bound("this-process")
			if got := marks.take(sessionID, holder.holderEpoch()); got != !anotherRead {
				t.Fatalf("take after bind = %t, want %t; only a holder read after the mark invalidates it", got, !anotherRead)
			}
			if marks.take(sessionID, holder.holderEpoch()) {
				t.Fatal("take left a mark for another start")
			}
		})
	}
}
