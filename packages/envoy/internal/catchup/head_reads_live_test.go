//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func dropCreationRecord(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Creation != nil {
			if err := stream.DeleteMsg(testnats.Context(t), record.Seq); err != nil {
				t.Fatalf("delete the creation record of %s at %d: %v", c.ctx, record.Seq, err)
			}
			return
		}
	}
	t.Fatalf("the head subject of %s holds no creation record", c.ctx)
}

func unconfirmedWithNoBackPointer(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	request := c.registerRequest()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, creation)
	for i, part := range parts {
		key, err := native.ContextAuthorityKey(c.sid, c.ctx, uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, part, 0)
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: request.Change, Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: request.Change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: uint64(len(parts)),
	}
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteKey(key, body, creation))
}

// A first retained head value with no back-pointer fails closed (R7): with its creation record
// gone from ENVOY_NOTIFICATIONS, a head value written without expected_revision is the first record
// a scan of its head subject reads, with no record before it. A follow's search for its change id,
// over a registration whose commit the writer stored so, reads that commit again once and answers
// unavailable with its retry interval, counting head/persisting once and writing no head; the
// resolver's scan of an unconfirmed registration stored so answers unavailable, counting
// head/persisting once.
func TestAFirstRetainedHeadWithNoBackPointerFailsClosed(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	t.Run("a follow's search for its change id", func(t *testing.T) {
		r := r.on(t)
		c := r.contextOf(1, rigSession, 0)
		r.writer.Register(catchuptest.Registration{
			SessionID: c.sid, ContextID: c.ctx, Scope: c.scope, Projects: c.projects, Topics: []string{alphaTopic},
			Watermark:       listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}},
			OmitBackPointer: true,
		})
		var commit catchuptest.HeadRecord
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Value != nil && record.Value.Change.Kind == listenerwire.CatchupChangeRegistration && record.Value.Registration.ContextRetirementPair == nil {
				commit = record
			}
		}
		if commit.Value == nil || commit.Value.ExpectedRevision != 0 {
			t.Fatalf("the writer's registration left the commit %+v, want one with no expected_revision", commit)
		}
		dropCreationRecord(t, r, c)
		var reads atomic.Int64
		subject := c.contextSubject()
		count := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if err == nil && read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0 && msg.Sequence == commit.Seq {
				reads.Add(1)
			}
			return msg, err
		}
		restorePinned := answerPinnedReads(t, a, count)
		restoreStore := catchup.AnswerStoreReadsForTest(a.service, count)
		healed, persisting := headMisses(t, a.service)
		before := r.writer.Head(c.sid, c.ctx)
		result, refusal := c.followAs(newChangeID(), betaTopic)
		restorePinned()
		restoreStore()
		if result != nil || refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			raw, _ := json.Marshal(struct {
				Result  *native.ContextCommitAnswer `json:"result"`
				Refusal *native.ContextRefusal      `json:"refusal"`
			}{result, refusal})
			t.Errorf("the follow over a first retained head with no back-pointer answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
		}
		if n := reads.Load(); n != 2 {
			t.Errorf("the follow's scan read the commit with no back-pointer %d times, want its read and one read again", n)
		}
		nowHealed, nowPersisting := headMisses(t, a.service)
		if nowPersisting-persisting != 1 || nowHealed != healed {
			t.Errorf("the follow counted %d persisting and %d healed head reads, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
		}
		if after := r.writer.Head(c.sid, c.ctx); after.Revision != before.Revision {
			t.Errorf("the refused follow moved the head from revision %d to %d, want no write", before.Revision, after.Revision)
		}
	})
	t.Run("the resolver's scan", func(t *testing.T) {
		r := r.on(t)
		c := r.contextOf(1, rigSession, 1)
		unconfirmedWithNoBackPointer(t, r, c)
		dropCreationRecord(t, r, c)
		healed, persisting := headMisses(t, a.service)
		got, err := catchup.ResolveForTest(testnats.Context(t), a.service, c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Outcome != listenerwire.CatchupResolutionUnavailable {
			t.Errorf("the resolver's scan of a first retained head with no back-pointer resolved %+v (%s), want unavailable", got.CatchupResolutionResult, got.Cause)
		}
		nowHealed, nowPersisting := headMisses(t, a.service)
		if nowPersisting-persisting != 1 || nowHealed != healed {
			t.Errorf("the resolver's scan counted %d persisting and %d healed head reads, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
		}
	})
}

// A listed head key whose read misses is read again with no read of the leader's index (R7, case
// (38)): N's registration enumerates the session's contexts, every read of the earlier context E's
// head key answers "no message", and the leader's index of E's head key, were it read, lists no
// message, as a deposed leader's can. N's registration reads E's head key a second time and answers
// unavailable with its retry interval, counting reader enumeration with outcome persisting once, and
// reads no index of E's head key.
func TestAListedHeadThatTheIndexOmitsIsReadAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	headKey := catchuptest.HeadKey(t, e.sid, e.ctx)
	var indexReads atomic.Int64
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if subject == headKey {
				indexReads.Add(1)
				status.Subjects = maps.Clone(status.Subjects)
				delete(status.Subjects, subject)
			}
			return status, nil
		},
	}})
	e.registered(alphaTopic)
	watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	healed, persisting := enumerationMisses(t, a.service)
	indexed := indexReads.Load()
	reads, restore := keySeam(t, a, catchuptest.ContextRecordsStream, headKey, nil, missEvery)
	answer, _ := n.admit(n.registerRequest(alphaTopic))
	restore()
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration whose earlier context's listed head missed twice was answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	if reads.Load() < 2 {
		t.Errorf("the registration read the earlier context's listed head key %d times, want a second read", reads.Load())
	}
	if got := indexReads.Load() - indexed; got != 0 {
		t.Errorf("the registration read the leader's index of the listed head key %d times, want none", got)
	}
	nowHealed, nowPersisting := enumerationMisses(t, a.service)
	if nowPersisting-persisting != 1 || nowHealed != healed {
		t.Errorf("the enumeration reader counted %d persisting and %d healed misses, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
	}
}
