//go:build natslive

package catchup_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// derivedIDs are the Nats-Msg-Id values a writer that derives a record's id from what the record
// names would set for a context record of kind, of session sid's context ctx, stored by request
// requestID: each is known to the session that sends the request, so a session can store a
// message under it first.
func derivedIDs(t *testing.T, sid, ctx string, kind listenerwire.CatchupContextRecordKind, requestID string) []string {
	t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the context subject: %v", err)
	}
	return []string{
		requestID,
		sid + "." + ctx + "." + requestID,
		string(kind) + "." + sid + "." + ctx + "." + requestID,
		sid + "." + ctx + "." + string(kind),
		subject + "." + string(kind),
		subject + "." + requestID,
	}
}

// Every record kind catch-up writes stores, and carries no Nats-Msg-Id, although a session has
// first stored a message in ENVOY_NOTIFICATIONS under each id a derived-id writer would give it
// (derivedIDs): the test writer stores those messages on the session's direct subject, which a
// session's send reaches, before each of catch-up's writes. The inventory walks the closed list of
// context record kinds and fails for a kind catch-up writes that has no row here; it walks only
// the context record kinds catch-up writes, so the owner's retirement, which fan-out writes and
// catch-up never does, has none. The dead-letter record is a record type of its own, not a kind of
// this list, and its rows are the dead-letter intake's.
func TestEveryCatchupRecordStoresWithNoMsgIdUnderATakenId(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	writes := map[listenerwire.CatchupContextRecordKind]func(requestID string) uint64{
		listenerwire.CatchupContextRegistration: func(requestID string) uint64 {
			request := c.registerRequest(alphaTopic)
			request.RequestID = requestID
			return admitted(t, "the registration", c.registerWith(request)).RegistrationSeq
		},
		listenerwire.CatchupContextFollow: func(requestID string) uint64 {
			result, refusal := c.followAs(requestID, betaTopic)
			return stored(t, "the follow", result, refusal)
		},
		listenerwire.CatchupContextUnfollow: func(requestID string) uint64 {
			result, refusal := c.unfollowAs(requestID, alphaTopic)
			return stored(t, "the unfollow", result, refusal)
		},
		listenerwire.CatchupContextRetirement: func(requestID string) uint64 {
			result, refusal := c.retireAs(requestID)
			return stored(t, "the retirement", result, refusal)
		},
	}
	direct := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	subject := c.contextSubject()
	for _, kind := range listenerwire.AllCatchupContextRecordKinds {
		if kind == listenerwire.CatchupContextOwnerRetirement {
			continue
		}
		write, ok := writes[kind]
		if !ok {
			t.Errorf("catch-up writes the context record kind %s, which has no row here", kind)
			continue
		}
		requestID := newRequestID()
		for _, id := range derivedIDs(t, rigSession, c.ctx, kind, requestID) {
			r.writer.NotificationUnderID(direct, id, []byte(`{"taken":"`+id+`"}`))
		}
		seq := write(requestID)
		msg, err := bus.NextBySubject(testnats.Context(t), r.js, bus.Stream, subject, seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) || err == nil && msg.Sequence != seq {
			t.Errorf("the %s was answered with the sequence %d, which holds no record of %s: its record was lost", kind, seq, subject)
			continue
		}
		if err != nil {
			t.Fatalf("read the %s record at %d: %v", kind, seq, err)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](msg.Data)
		if err != nil || record.Kind != kind || record.RequestID != requestID {
			t.Errorf("the record at %d is %+v (%v), want the %s of request %s", seq, record, err, kind, requestID)
		}
		if ids := msg.Header.Values(jetstream.MsgIDHeader); len(ids) != 0 {
			t.Errorf("the %s record carries the Nats-Msg-Id %v, want none", kind, ids)
		}
	}
}

// A retirement whose store acknowledgement is dropped is resolved by reading the subject: the
// replica's proxy holds back the acknowledgement of the retirement's publish, so the service reads
// the context subject, finds its retirement there, and answers it; the subject holds that one
// retirement after the registration, and the replica published one record on it.
func TestARetirementWhoseAcknowledgementIsDroppedIsReadBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	registration := c.registered(alphaTopic)
	next := r.streamInfo(bus.Stream).State.LastSeq + 1
	dropped := a.proxy.WithholdPublishAck(bus.Stream, next)
	t.Cleanup(dropped.Release)
	requestID := newRequestID()
	before := len(a.subjects(t))
	result, refusal := c.retireAs(requestID)
	seq := stored(t, "the retirement whose acknowledgement was dropped", result, refusal)
	select {
	case <-dropped.Held():
	default:
		t.Fatalf("the retirement's acknowledgement at %d was not held back, so nothing was dropped", next)
	}
	if seq != next {
		t.Errorf("the retirement was answered with the sequence %d, want its record's %d", seq, next)
	}
	records := c.records()
	if len(records) != 2 || records[0].seq != registration.RegistrationSeq || records[1].seq != next ||
		records[1].record.Kind != listenerwire.CatchupContextRetirement || records[1].record.RequestID != requestID {
		t.Errorf("the context subject holds %+v, want the registration and one retirement of request %s at %d", records, requestID, next)
	}
	published := a.subjects(t)[before:]
	if n := slices.Index(published, c.contextSubject()); n < 0 || slices.Contains(published[n+1:], c.contextSubject()) {
		t.Errorf("the replica published on %s %v during the retirement, want one record", c.contextSubject(), published)
	}
}
