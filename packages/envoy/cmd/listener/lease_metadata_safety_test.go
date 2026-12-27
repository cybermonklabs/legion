package main

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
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
	r.store.put(leaseFields{Holder: "other", Boot: "other", AcquisitionID: "other"})
	older := r.store.latest()
	r.step(r.a)
	r.store.put(leaseFields{Holder: "newer", Boot: "newer", AcquisitionID: "newer"})
	r.step(r.a)
	if r.a.claim != nil {
		t.Fatal("control: the standby unexpectedly has a claim")
	}
	r.a.link.fault = func(call leaseAnswerCall, through func() leaseAnswer) leaseAnswer {
		if !call.write {
			return leaseAnswer{entry: older}
		}
		return through()
	}
	r.step(r.a)
	if r.a.Holding() {
		t.Fatal("a standby acquired a lagging older record")
	}
}
