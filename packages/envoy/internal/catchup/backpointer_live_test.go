//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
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

// headMisses is the head reader's healed and persisting counts that service serves.
func headMisses(t *testing.T, service *catchup.Service) (healed, persisting int64) {
	t.Helper()
	return readMisses(t, service, catchup.ReadMissHead, catchup.ReadMissHealed), readMisses(t, service, catchup.ReadMissHead, catchup.ReadMissPersisting)
}

// passOverRecord answers each forward read of subject in ENVOY_NOTIFICATIONS that replica a makes
// on its pinned and its storage connections, whose leader's answer is the record at seq, with the
// record after it instead, as a read that passes over a record under the leader's cache fault does,
// the first times times. It answers how many reads it passed over the record in, and the function
// that puts the leader's answers back.
func passOverRecord(t *testing.T, r *rig, a *replica, subject string, seq uint64, times int64) (*atomic.Int64, func()) {
	t.Helper()
	operator, ctx := &bus.Client{Conn: r.operator}, testnats.Context(t)
	var left atomic.Int64
	left.Store(times)
	passed := &atomic.Int64{}
	seam := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err != nil || read.Stream != bus.Stream || read.Subject != subject || read.Seq == 0 || msg.Sequence != seq || left.Add(-1) < 0 {
			return msg, err
		}
		passed.Add(1)
		return operator.NextBySubject(ctx, bus.Stream, subject, seq+1)
	}
	pinned := answerPinnedReads(t, a, seam)
	var once sync.Once
	restore := catchup.AnswerStoreReadsForTest(a.service, seam)
	put := func() {
		pinned()
		once.Do(restore)
	}
	t.Cleanup(put)
	return passed, put
}

// recordOf is the record of c's head subject at revision of its head key.
func recordOf(t *testing.T, r *rig, c *contextClient, revision uint64) catchuptest.HeadRecord {
	t.Helper()
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Revision == revision {
			return record
		}
	}
	t.Fatalf("the head subject of %s holds no record of revision %d", c.ctx, revision)
	return catchuptest.HeadRecord{}
}

// Case (37): each head value names the revision its write expected, and a seam of the bus makes a
// scan of a head subject pass over one head record, once. The record after the one passed over
// names the passed revision, so the scan reads the subject again and takes the passed record,
// counting head/healed: the resolver's row 3 scan resolves the pair it resolves with no seam, and
// step 2's search for a retried follow's change id finds the follow's own record, so the retry
// answers the first commit and the follow is not applied twice. With the seam passing over the
// record on both reads, the read answers unavailable and counts head/persisting.
func TestAHeadScanThatPassesOverAHeadRecordReadsAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	for _, run := range []struct {
		name  string
		index int
		times int64
	}{
		{name: "once", index: 0, times: 1},
		{name: "on both reads", index: 1, times: 2},
	} {
		t.Run("the resolver's row 3 scan "+run.name, func(t *testing.T) {
			r := r.on(t)
			c := r.contextOf(1, rigSession, run.index)
			_, own, ownSeq := unconfirmedRegistration(t, r, c)
			follow := r.writer.ContextRecord(listenerwire.CatchupContextRecord{SessionID: c.sid, ContextID: c.ctx, Kind: listenerwire.CatchupContextFollow, Topics: []string{alphaTopic}})
			if got := recordOfSeq(t, r, c, follow).Value.ExpectedRevision; got != own {
				t.Fatalf("the follow after the registration names expected_revision %d, want the registration's revision %d", got, own)
			}
			want := resolutionWant(3, listenerwire.CatchupResolutionPair, ownSeq, r.writer.RegistrationStream())
			healed, persisting := headMisses(t, a.service)
			passed, restore := passOverRecord(t, r, a, c.contextSubject(), ownSeq, run.times)
			got, err := catchup.ResolveForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			restore()
			if err != nil {
				t.Fatal(err)
			}
			if passed.Load() != run.times {
				t.Fatalf("the seam passed over the registration's own record %d times, want %d", passed.Load(), run.times)
			}
			nowHealed, nowPersisting := headMisses(t, a.service)
			if run.times == 1 {
				if got.CatchupResolutionResult.Outcome != want.Outcome || got.Row != want.Row || got.Pair == nil || *got.Pair != *want.Pair {
					t.Errorf("the scan that passed over the registration's own record once resolved %+v (%s), want %+v, as with no seam", got.CatchupResolutionResult, got.Cause, want.CatchupResolutionResult)
				}
				if nowHealed-healed != 1 || nowPersisting != persisting {
					t.Errorf("the scan counted %d healed and %d persisting head reads, want 1 healed", nowHealed-healed, nowPersisting-persisting)
				}
				return
			}
			if got.Outcome != listenerwire.CatchupResolutionUnavailable {
				t.Errorf("the scan that passed over the registration's own record on both reads resolved %+v (%s), want unavailable", got.CatchupResolutionResult, got.Cause)
			}
			if nowPersisting-persisting != 1 || nowHealed != healed {
				t.Errorf("the scan counted %d persisting and %d healed head reads, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
			}
		})
		t.Run("step 2's search for a retried change "+run.name, func(t *testing.T) {
			r := r.on(t)
			c := r.contextOf(1, rigSession, 2+run.index)
			c.registered(alphaTopic)
			change := newChangeID()
			first, refusal := c.followAs(change, betaTopic)
			if first == nil {
				raw, _ := json.Marshal(refusal)
				t.Fatalf("the follow was refused %s, want it stored", raw)
			}
			committed := r.writer.Head(c.sid, c.ctx)
			witness := r.writer.WriteHead(c.sid, c.ctx, *committed.Value, committed.Revision)
			r.writer.Landed(c.sid, c.ctx, witness)
			if got := recordOf(t, r, c, witness).Value.ExpectedRevision; got != committed.Revision {
				t.Fatalf("the witness record after the follow names expected_revision %d, want the follow's revision %d", got, committed.Revision)
			}
			healed, persisting := headMisses(t, a.service)
			passed, restore := passOverRecord(t, r, a, c.contextSubject(), first.Seq, run.times)
			retry, refusal := c.followAs(change, betaTopic)
			restore()
			if passed.Load() != run.times {
				t.Fatalf("the seam passed over the follow's own record %d times, want %d", passed.Load(), run.times)
			}
			nowHealed, nowPersisting := headMisses(t, a.service)
			if head := r.writer.Head(c.sid, c.ctx); head.Revision != witness {
				t.Errorf("the retried follow moved the head from revision %d to %d, %+v; want the follow applied once", witness, head.Revision, head.Value)
			}
			if run.times == 1 {
				if retry == nil || !sameCommit(*retry, *first) {
					raw, _ := json.Marshal(struct {
						Retry   *native.ContextCommitAnswer `json:"retry"`
						Refusal *native.ContextRefusal      `json:"refusal"`
					}{retry, refusal})
					t.Errorf("the retried follow answered %s, want the first commit %+v", raw, *first)
				}
				if nowHealed-healed != 1 || nowPersisting != persisting {
					t.Errorf("the retried follow counted %d healed and %d persisting head reads, want 1 healed", nowHealed-healed, nowPersisting-persisting)
				}
				return
			}
			if retry != nil || refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				raw, _ := json.Marshal(struct {
					Retry   *native.ContextCommitAnswer `json:"retry"`
					Refusal *native.ContextRefusal      `json:"refusal"`
				}{retry, refusal})
				t.Errorf("the retried follow whose own record both reads passed over answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			if nowPersisting-persisting != 1 || nowHealed != healed {
				t.Errorf("the retried follow counted %d persisting and %d healed head reads, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
			}
		})
	}
}

// recordOfSeq is the record of c's head subject at seq of ENVOY_NOTIFICATIONS.
func recordOfSeq(t *testing.T, r *rig, c *contextClient, seq uint64) catchuptest.HeadRecord {
	t.Helper()
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Seq == seq {
			return record
		}
	}
	t.Fatalf("the head subject of %s holds no record at %d", c.ctx, seq)
	return catchuptest.HeadRecord{}
}

// Answer 16's case: a head value written without expected_revision reads as 0, which no record
// names, since the creation record comes first. A registration whose commit the writer stores with
// no back-pointer leaves a head subject whose scan finds that commit after the creation record: a
// follow's search for its change id reads the subject again once, finds the same records, and the
// follow answers unavailable with its retry interval, counting head/persisting, and writes no head.
func TestAHeadWithNoBackPointerFailsClosed(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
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
		t.Errorf("the follow over a head with no back-pointer answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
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
}

// A context registers over a head key that holds a delete marker, so its creation record expects
// the marker's revision. The creation record, as the bucket's source stored it, holds no
// expected_revision member, and the first head value after it names the creation record's revision.
func TestACreationRecordCarriesNoBackPointer(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	created := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, created)
	records, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.Delete(testnats.Context(t), key); err != nil {
		t.Fatalf("delete the head key: %v", err)
	}
	marker := r.writer.Head(c.sid, c.ctx)
	if !marker.Marker {
		t.Fatalf("the head key holds %+v after its delete, want a delete marker", marker)
	}
	markerSeq := r.writer.Landed(c.sid, c.ctx, marker.Revision)
	request := c.registerRequest(alphaTopic)
	challenge := challenged(t, "the registration over the delete marker", c.registerWith(request))
	answer := c.registerWith(acknowledging(request, challenge.Challenge))

	client, subject := &bus.Client{Conn: r.operator}, c.contextSubject()
	var creation, next *bus.SubjectMessage
	for from := markerSeq + 1; next == nil; {
		msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read %s from %d: %v", subject, from, err)
		}
		from = msg.Sequence + 1
		var members map[string]json.RawMessage
		if json.Unmarshal(msg.Data, &members) != nil {
			continue
		}
		switch {
		case creation == nil && members["create"] != nil:
			creation = &msg
		case creation != nil && members["registration"] != nil:
			next = &msg
		}
	}
	if creation == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the head subject holds no creation record after the marker's record at %d, under the answer %s", markerSeq, raw)
	}
	if bytes.Contains(creation.Data, []byte(`"expected_revision"`)) {
		t.Errorf("the creation record %s at %d holds an expected_revision member, want none", creation.Data, creation.Sequence)
	}
	if next == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the head subject holds no head value after the creation record at %d, under the answer %s", creation.Sequence, raw)
	}
	creationRevision := recordOfSeq(t, r, c, creation.Sequence).Revision
	if got := recordOfSeq(t, r, c, next.Sequence).Value.ExpectedRevision; got != creationRevision {
		t.Errorf("the first head value after the creation record names expected_revision %d, want the creation record's revision %d", got, creationRevision)
	}
	admitted(t, "the registration over the delete marker", answer)
}
