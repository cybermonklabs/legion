//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// headsFilter is the filter of session sid's head keys in the bucket's stream.
func headsFilter(sid string) string {
	return "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + sid + ".*"
}

// passOver makes each next-record read under filter in the bucket's stream that replica a makes on
// its pinned and storage connections pass over the key whose subject is key, as a read that skips a
// record does: a read the leader answers with key's message is answered with the next message under
// filter after it. It counts the reads it passed over key in.
func passOver(t *testing.T, r *rig, a *replica, filter, key string) *atomic.Int64 {
	t.Helper()
	passed := &atomic.Int64{}
	operator := &bus.Client{Conn: r.operator}
	ctx := testnats.Context(t)
	seam := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if read.Stream != catchuptest.ContextRecordsStream || read.Subject != filter || read.Seq == 0 {
			return msg, err
		}
		for err == nil && msg.Subject == key {
			passed.Add(1)
			msg, err = operator.NextBySubject(ctx, read.Stream, filter, msg.Sequence+1)
		}
		return msg, err
	}
	answerPinnedReads(t, a, seam)
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, seam))
	return passed
}

// The enumeration of a session's contexts lists the session's head keys from the per-subject index
// and reads each by last-by-subject (case (38)): with a seam that makes every next-record read under
// h.<sid>.* pass over the head key of E, whose position holds the session's lowest watermark, N's
// registration takes E's watermark as its first, as it does with no seam (row (k) of the watermark
// table), so N's first read tells the retention gap; and Dispatch's removal of the topic that E, O and
// N follow unfollows it in all three.
func TestTheEnumerationListsFromTheIndexAndReadsEachKeyByLastBySubject(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{
		hooks: catchup.Hooks{RetentionTTL: retentionTTL, ClockSkew: new(retentionSkew)},
		env:   []string{catchup.ReadBoundSetting + "=" + retentionBound.String()},
	})
	r := d.r
	row := watermarkRow{t: t, r: r, sid: rigSession}
	e, o, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1), r.contextOf(1, rigSession, 2)
	e.registered(alphaTopic)
	o.registered(alphaTopic)
	mark := row.mark(e)
	var unread []uint64
	for range 2 {
		unread = append(unread, row.copyIn(e.ctx, retentionCopyTTL))
	}
	for _, seq := range unread {
		r.gone(seq)
	}
	row.copyIn(o.ctx, "")
	row.mark(o)
	passOver(t, r, d.a, headsFilter(rigSession), catchuptest.HeadKey(t, e.sid, e.ctx))

	result := n.registered(alphaTopic)
	if result.AccountedSeq != mark.TailSeq || !result.AccountedAt.Equal(mark.TailAt) {
		t.Errorf("N's first watermark is %d at %s, want E's %d at %s, the session's lowest, as with no seam", result.AccountedSeq, result.AccountedAt, mark.TailSeq, mark.TailAt)
	}
	row.adopt(n, result)
	read, frames := row.firstRead(n)
	row.retentionGap("N's first read", read, frames, result.AccountedSeq)

	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the removal was answered %s, want a result", raw)
	}
	for _, c := range []*contextClient{e, o, n} {
		if following(t, c, alphaTopic) {
			t.Errorf("the removal answered %d contexts while %s still follows %s", answer.Result.Contexts, c.ctx, alphaTopic)
		}
	}
	if t.Failed() {
		return
	}
	var seq uint64
	for _, c := range []*contextClient{e, o, n} {
		seq = max(seq, unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
	}
	removedFrom(t, "the removal", request, answer, 3, seq)
}

// olderListing answers listings of the session's head keys as an older state of the bucket's
// stream does: below, a last sequence below the registration's acknowledged commit, and without
// omit, the subject of an earlier context's head key. left is how many listings it still answers;
// listed counts every listing of the session it met, and answered those it answered.
type olderListing struct {
	omit             string
	below            uint64
	left             atomic.Int64
	listed, answered atomic.Int64
}

// olderListings is the replica's HeadsListing hook on the listing seam's state.
func olderListings(seam *atomic.Pointer[olderListing]) func(context.Context, string, func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
	return func(_ context.Context, sid string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		status, err := list()
		older := seam.Load()
		if err != nil || sid != rigSession || older == nil {
			return status, err
		}
		older.listed.Add(1)
		if older.left.Add(-1) < 0 {
			return status, nil
		}
		older.answered.Add(1)
		status.Subjects = maps.Clone(status.Subjects)
		delete(status.Subjects, older.omit)
		status.LastSequence = older.below
		return status, nil
	}
}

// An enumeration whose listing comes from a state of the bucket's stream below the registration's
// acknowledged commit, a state before the earlier context E's head key was written, reads the listing
// again once (case (38)): with the seam on both listings N's registration answers unavailable with
// its retry and takes no first watermark from them; its retry, with the seam on the first listing
// alone, takes the second, which lists E, and answers E's watermark as its first.
func TestAnEnumerationBelowItsAnchorIsReadAgainOnceThenUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	var seam atomic.Pointer[olderListing]
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{HeadsListing: olderListings(&seam)}})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	mark := watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n.ctx})
	records := r.writer.Records(e.sid, e.ctx)
	if len(records) == 0 {
		t.Fatalf("the head subject of %s holds no record", e.ctx)
	}
	omit, below := catchuptest.HeadKey(t, e.sid, e.ctx), records[0].Revision-1

	both := &olderListing{omit: omit, below: below}
	both.left.Store(2)
	seam.Store(both)
	answer, request := n.admit(n.registerRequest(alphaTopic))
	seam.Store(nil)
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration whose two listings came from the stream at %d was answered %s, want unavailable with retry_after_ms %d", below, raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	if both.listed.Load() != 2 || both.answered.Load() != 2 {
		t.Errorf("the registration took %d listings, %d of them from the older state, want 2 of 2: one listing read again once", both.listed.Load(), both.answered.Load())
	}

	once := &olderListing{omit: omit, below: below}
	once.left.Store(1)
	seam.Store(once)
	retry := admitted(t, "the retry", n.registerWith(retryOf(request)))
	seam.Store(nil)
	if once.listed.Load() != 2 || once.answered.Load() != 1 {
		t.Errorf("the retry took %d listings, %d of them from the older state, want 2, the first from the older state", once.listed.Load(), once.answered.Load())
	}
	if retry.AccountedSeq != mark.TailSeq || !retry.AccountedAt.Equal(mark.TailAt) {
		t.Errorf("the retry's first watermark is %d at %s, want E's %d at %s from the listing read again", retry.AccountedSeq, retry.AccountedAt, mark.TailSeq, mark.TailAt)
	}
}

// enumerationMisses is the enumeration reader's healed and persisting counts that service serves.
func enumerationMisses(t *testing.T, service *catchup.Service) (healed, persisting int64) {
	t.Helper()
	return readMisses(t, service, catchup.ReadMissEnumeration, catchup.ReadMissHealed), readMisses(t, service, catchup.ReadMissEnumeration, catchup.ReadMissPersisting)
}

// A head key that the listing names and whose last-by-subject read answers "no message" again on its
// second read makes N's registration answer unavailable with its retry interval, and counts reader
// enumeration with outcome persisting.
func TestAListedHeadWhoseReadMissesTwiceAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	healed, persisting := enumerationMisses(t, a.service)
	reads, restore := keySeam(t, a, catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, e.sid, e.ctx), nil, missEvery)
	answer, _ := n.admit(n.registerRequest(alphaTopic))
	restore()
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration whose earlier context's head missed twice was answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	if reads.Load() < 2 {
		t.Errorf("the registration read the earlier context's head key %d times, want a second read", reads.Load())
	}
	nowHealed, nowPersisting := enumerationMisses(t, a.service)
	if nowPersisting-persisting != 1 || nowHealed != healed {
		t.Errorf("the enumeration reader counted %d persisting and %d healed misses, want 1 persisting", nowPersisting-persisting, nowHealed-healed)
	}
}

// slotMessage is session sid's slot record as the leader holds it, its body and its revision.
func slotMessage(t *testing.T, r *rig, sid string) ([]byte, uint64) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, slotSubject(t, sid))
	if err != nil {
		t.Fatalf("read the slot record of %s: %v", sid, err)
	}
	return msg.Data, msg.Sequence
}

// The slot record's validation write stores the record again, unchanged, at the revision read: it
// succeeds over the record as read, a record changed since refuses it, and an acknowledgement
// flagged duplicate refuses it too, each refusal ErrHeadMoved.
func TestTheSlotValidationWriteIsRefusedByAChangedSlotAndByADuplicate(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c, other := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	c.registered(alphaTopic)
	ctx := testnats.Context(t)
	body, revision := slotMessage(t, r, rigSession)
	if err := catchup.ValidateSlotForTest(ctx, a.service, rigSession, revision, body); err != nil {
		t.Fatalf("the validation of the slot record as read at %d: %v", revision, err)
	}
	validated, at := slotMessage(t, r, rigSession)
	if at <= revision || !bytes.Equal(validated, body) {
		t.Errorf("after its validation the slot record holds %s at %d, want %s again past %d", validated, at, body, revision)
	}

	other.registered(alphaTopic)
	_, changed := slotMessage(t, r, rigSession)
	if err := catchup.ValidateSlotForTest(ctx, a.service, rigSession, at, validated); !errors.Is(err, catchup.ErrHeadMoved) {
		t.Errorf("the validation at %d of a slot record changed at %d = %v, want ErrHeadMoved", at, changed, err)
	}
	if _, now := slotMessage(t, r, rigSession); now != changed {
		t.Errorf("the refused validation moved the slot record from %d to %d", changed, now)
	}

	current, revision := slotMessage(t, r, rigSession)
	slot := slotSubject(t, rigSession)
	var flagged atomic.Int64
	restore := catchup.PinnedClientForTest(a.service).AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := stream()
		if write.Subject == slot {
			flagged.Add(1)
			ack.Duplicate = true
		}
		return ack, err
	})
	err := catchup.ValidateSlotForTest(ctx, a.service, rigSession, revision, current)
	restore()
	if flagged.Load() != 1 {
		t.Fatalf("the validation sent %d writes of the slot record, want one", flagged.Load())
	}
	if !errors.Is(err, catchup.ErrHeadMoved) {
		t.Errorf("the validation whose acknowledgement was flagged duplicate = %v, want ErrHeadMoved", err)
	}
}

// heldEnumeration is a replica's HeadsListed hook that holds the first enumeration of the rig's
// session after armed is set, once it has its listing: it sends on held and waits for resume.
func heldEnumeration(armed *atomic.Bool, held chan<- struct{}, resume <-chan struct{}) func(context.Context, string) {
	return func(ctx context.Context, sid string) {
		if sid != rigSession || !armed.CompareAndSwap(true, false) {
			return
		}
		held <- struct{}{}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}
}

// A head that another registration of the session stores while a registration enumerates the
// session's contexts for its first watermark leaves that registration its own result: a retry held
// once it has its listing, while the other context registers, answers its saved commit and first
// watermark. The other context's challenge comes first: it stores the session's read fence, so the
// bucket's last message is no head of the session, and a forward read of the session's head keys
// ends at a read that answers "no message".
func TestAHeadAnotherRegistrationStoresDuringTheEnumerationLeavesARegistrationItsOwnResult(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed atomic.Bool
	held, resume := make(chan struct{}, 1), make(chan struct{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{HeadsListed: heldEnumeration(&armed, held, resume)}})
	c, other := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	first := admitted(t, "the registration", answer)
	otherRequest := other.registerRequest(alphaTopic)
	challenge := challenged(t, "the other context's registration", other.registerWith(otherRequest))
	armed.Store(true)
	retried := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, retryOf(request)))
	testwait.Receive(t, "the retry's enumeration to hold", held)
	admitted(t, "the other context's registration", other.registerWith(acknowledging(otherRequest, challenge.Challenge)))
	close(resume)
	got := testwait.Receive(t, "the retried registration's answer", retried)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if retry := got.answer.Result; retry == nil || !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID ||
		retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) {
		raw, _ := json.Marshal(got.answer)
		t.Fatalf("the retry was answered %s, want its own commit %+v under %s with the first watermark %d at %s",
			raw, first.Commit, first.MailboxStreamID, first.AccountedSeq, first.AccountedAt)
	}
}

// A head written again above the bucket's last sequence while an enumeration holds, after its
// listing and before its reads, is still read: N's tail check is held there while E, whose position
// holds the session's lowest watermark, follows a second topic, and the check answers E's watermark
// as N's first. A forward read bounded at the bucket's last sequence read before it would no longer
// find E's head, whose earlier revision the bucket's one version of each key has dropped.
func TestAHeadRewrittenAboveTheBoundDuringTheEnumerationIsStillRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed atomic.Bool
	held, resume := make(chan struct{}, 1), make(chan struct{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{HeadsListed: heldEnumeration(&armed, held, resume)}})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	mark := watermarkRow{t: t, r: r, sid: rigSession}.mark(e)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: n.ctx})
	if result := n.registered(alphaTopic); result.AccountedSeq != mark.TailSeq || !result.AccountedAt.Equal(mark.TailAt) {
		t.Fatalf("N's registration took the first watermark %d at %s, want E's %d at %s", result.AccountedSeq, result.AccountedAt, mark.TailSeq, mark.TailAt)
	}
	armed.Store(true)
	requestID := newRequestID()
	checked := askAsync[listenerwire.CatchupTailAnswer](n, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: requestID}))
	testwait.Receive(t, "N's tail check's enumeration to hold", held)
	bound := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	e.followed(betaTopic)
	if h := r.writer.Head(e.sid, e.ctx); h.Revision <= bound {
		t.Fatalf("E's head is at %d after its follow, want above %d, the bucket's last sequence while the enumeration held", h.Revision, bound)
	}
	close(resume)
	got := testwait.Receive(t, "N's tail check's answer", checked)
	if got.err != nil {
		t.Fatal(got.err)
	}
	tail := registeredTail(t, "N's tail check", got.answer)
	if got.answer.RequestID != requestID || tail.Registration.AccountedSeq != mark.TailSeq || !tail.Registration.AccountedAt.Equal(mark.TailAt) {
		t.Errorf("N's tail check answered request %s with the first watermark %d at %s, want request %s with E's %d at %s, E's head read at its revision past %d",
			got.answer.RequestID, tail.Registration.AccountedSeq, tail.Registration.AccountedAt, requestID, mark.TailSeq, mark.TailAt, bound)
	}
}
