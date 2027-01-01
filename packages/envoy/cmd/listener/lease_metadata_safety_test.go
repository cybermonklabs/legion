package main

import (
	"context"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type leaseSafetyStreams struct {
	jetstream.JetStream
	store *leaseAnswerStore
}

func (s leaseSafetyStreams) Conn() *natsgo.Conn { return nil }

func (s leaseSafetyStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return leaseAnswerStream{info: jetstream.StreamInfo{
		Config:  jetstream.StreamConfig{Name: name},
		Created: s.store.created,
		State:   jetstream.StreamState{FirstSeq: s.store.latest().revision, LastSeq: s.store.sequence, Msgs: 1},
		Cluster: &jetstream.ClusterInfo{Leader: "lease-answer-server"},
	}}, nil
}

func TestAMissingCopyCannotReleaseAnUnansweredRenewalWhosePredecessorAgedOutOfHistory(t *testing.T) {
	r := newLeaseAnswerRig(t)
	r.a.kv = bus.NewKeyValue(leaseAnswerLegacy{}, r.a.link, leaseSafetyStreams{store: r.store})
	r.step(r.a)
	known := r.store.latest().revision
	lost := r.answerOnce(isLeaseWrite, "applied and lost", 0)
	r.step(r.a)
	if !*lost || r.store.latest().revision <= known || r.store.record().Released {
		t.Fatalf("control: renewal lost %v at revision %d after known %d", *lost, r.store.latest().revision, known)
	}
	r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if !call.write {
			return leaseAnswer{err: jetstream.ErrKeyNotFound}
		}
		return through()
	}
	if err := r.a.Release(t.Context()); err == nil {
		t.Fatalf("Stop reported success although FirstSeq only passed predecessor %d and own renewal %d remains unreleased: %+v", known, r.store.latest().revision, r.store.record().leaseFields)
	}
	r.a.link.fault = nil
	if err := r.a.Release(t.Context()); err != nil {
		t.Fatalf("release after the copy catches up: %v", err)
	}
	r.requireReleased(r.a)
}

func TestAStandbyReadingAnOlderCopyAfterAReleaseKeepsPollingWithoutAClaim(t *testing.T) {
	r := newLeaseAnswerRig(t)
	r.store.put(leaseFields{Holder: "other", Boot: "other", AcquisitionID: "other", Subscribed: true})
	older := r.store.latest()
	r.step(r.a)
	for range 2 * int(leaseTTL/leaseStandbyPoll) {
		r.advance(leaseStandbyPoll)
		r.store.put(leaseFields{Holder: "newer", Boot: "newer", AcquisitionID: "newer"})
		r.step(r.a)
	}
	if r.a.claim != nil {
		t.Fatal("control: the standby unexpectedly has a claim")
	}
	writes := 0
	r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if !call.write {
			return leaseAnswer{entry: older}
		}
		writes++
		return through()
	}
	r.step(r.a)
	if status := r.a.Status(); status.ActiveInstance != "newer" {
		t.Fatalf("an older copy replaced the current holder's sighting: %+v", status)
	}
	r.advance(leaseTTL - time.Nanosecond)
	r.step(r.a)
	if status := r.a.Status(); status.FailingReason != "" {
		t.Fatalf("the older copy was reported unavailable before a TTL without a current read: %+v", status)
	}
	r.advance(time.Nanosecond)
	r.step(r.a)
	if status := r.a.Status(); !strings.Contains(status.FailingReason, "read lease") || !strings.Contains(status.FailingReason, errLeaseUnproven.Error()) {
		t.Fatalf("a copy that stayed behind for a TTL did not report a lease read failure: %+v", status)
	}
	r.advance(leaseTTL)
	r.step(r.a)
	if status := r.a.Status(); status.Holding || status.Failing != leaseTTL || !strings.Contains(status.FailingReason, errLeaseUnproven.Error()) {
		t.Fatalf("a copy that stayed behind for two TTLs did not retain its read failure without acquiring: %+v", status)
	}
	if writes != 0 {
		t.Fatalf("a standby wrote %d times while every read was behind its last known revision", writes)
	}
	r.a.link.fault = nil
	r.store.entries = nil
	r.step(r.a)
	r.advance(leaseTTL)
	r.step(r.a)
	if status := r.a.Status(); !status.Holding || status.StaleBinding || !status.Settle {
		t.Fatalf("taking the later absent record imported the older copy's binding evidence: %+v", status)
	}
}
