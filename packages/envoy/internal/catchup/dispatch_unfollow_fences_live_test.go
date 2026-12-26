//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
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

func removalReads(t *testing.T, d *dispatchCase, answer bus.StreamReadAnswer) {
	t.Helper()
	t.Cleanup(catchup.AnswerStoreReadsForTest(d.a.service, answer))
	answerPinnedReads(t, d.a, answer)
}

func TestDispatchsRemovalPassesStep2EveryNamedTopic(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	older := headMessage(t, d.r, c)
	c.followed(betaTopic)
	var answered atomic.Bool
	removalReads(t, d, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == older.Subject && read.Seq == 0 && answered.CompareAndSwap(false, true) {
			return older, nil
		}
		return leader()
	})
	request := removal(rigSession, newChangeID(), alphaTopic, betaTopic)
	answer := d.remove(request)
	if !answered.Load() {
		t.Fatal("the removal never read the older head")
	}
	removedFrom(t, "the removal selected from an older head", request, answer, 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic, betaTopic}, nil))
	lines := d.logs.committedLines(request.Change)[c.ctx]
	if len(lines) == 0 {
		t.Fatal("the removal logged no committed removal")
	}
	for _, line := range lines {
		digests, ok := line["topic_digests"].([]any)
		want := topicDigests(t, []string{alphaTopic, betaTopic})
		slices.Sort(want)
		if !ok || len(digests) != 2 || digests[0] != want[0] || digests[1] != want[1] {
			t.Errorf("the removal logged topic_digests %v, want the sorted digests %v", line["topic_digests"], want)
		}
	}
}

func TestDispatchsRemovalRecomputesNamedFormsAfterARefusedCommit(t *testing.T) {
	var armed atomic.Bool
	var target atomic.Pointer[string]
	held, resume := make(chan struct{}, 1), make(chan struct{}, 1)
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		key := target.Load()
		if key == nil || subject != *key || !armed.CompareAndSwap(true, false) {
			return
		}
		held <- struct{}{}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}}})
	defer close(resume)
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	target.Store(&key)
	armed.Store(true)
	request := removal(rigSession, newChangeID(), alphaTopic, betaTopic)
	answer := d.sendAsync(encode(t, request))
	testwait.Receive(t, "the removal's first commit before its send", held)
	b := d.r.start("b", 1, replicaConfig{})
	commit, err := catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, newChangeID(), []string{betaTopic})
	if err != nil || commit.Seq == 0 {
		t.Fatalf("the other replica's follow before the held commit: %+v, %v", commit, err)
	}
	resume <- struct{}{}
	got := testwait.Receive(t, "the removal after its first commit was refused", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	removedFrom(t, "the removal recomputed after a refused commit", request, got.answer, 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic, betaTopic}, nil))
}

// A follow that another replica commits under Dispatch's derived change id while the removal's own
// commit is held is a found change that is not the removal, on the retry of step 2 as at the first
// lookup: the removal's held commit is refused, its next step 2 finds the follow by the derived
// id, and Dispatch's request is refused bad_request, logged, with no write of its own, and C1 still
// follows both topics.
func TestDispatchsRemovalRefusesAFollowUnderItsDerivedIDThatItsRetryFinds(t *testing.T) {
	var armed atomic.Bool
	var target atomic.Pointer[string]
	held, resume := make(chan struct{}, 1), make(chan struct{}, 1)
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		key := target.Load()
		if key == nil || subject != *key || !armed.CompareAndSwap(true, false) {
			return
		}
		held <- struct{}{}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}}})
	defer close(resume)
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	target.Store(&key)
	armed.Store(true)
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.sendAsync(encode(t, request))
	testwait.Receive(t, "the removal's first commit before its send", held)
	b := d.r.start("b", 1, replicaConfig{})
	commit, err := catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, derivedOf(t, request.Change, c), []string{betaTopic})
	if err != nil || commit.Seq == 0 {
		t.Fatalf("the other replica's follow under the derived id before the held commit: %+v, %v", commit, err)
	}
	last := d.bucketLast()
	resume <- struct{}{}
	got := testwait.Receive(t, "the removal after its first commit was refused", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusedRemoval(t, "the removal whose retry found the follow", request.RequestID, got.answer, listenerwire.CatchupRefusalBadRequest)
	if after := d.bucketLast(); after != last {
		t.Errorf("the refused removal moved the bucket's last sequence from %d to %d", last, after)
	}
	if !d.logs.refusalLogged(request.Change) {
		t.Error("the replica logged no refusal of the removal")
	}
	if !following(t, c, alphaTopic, betaTopic) {
		t.Error("after the refused removal C1 no longer follows both topics")
	}
}

// Dispatch's removal answers its own commit where the context's head moves on past it before the
// removal checks the change it found: another replica, which serves no endpoint, so the removal
// reaches the first, commits a follow under a change id of its own over the removal's commit while
// the removal waits for that commit's landing, so the check reads a head whose newest change is the
// follow and finds the removal by its derived id further back; the removal answers one context at
// its commit's sequence, and C1 follows only the other topic.
func TestDispatchsRemovalAnswersItsCommitAfterTheHeadMovesOnPastIt(t *testing.T) {
	var armed atomic.Bool
	var registered atomic.Uint64
	var other atomic.Pointer[replica]
	var c *contextClient
	followed := make(chan error, 1)
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{
		LandingReading: func(ctx context.Context, _ string, revision uint64) {
			if revision <= registered.Load() || !armed.CompareAndSwap(true, false) {
				return
			}
			_, err := catchup.CollectionFollowForTest(ctx, other.Load().service, c.sid, c.ctx, newChangeID(), []string{betaTopic})
			followed <- err
		},
	}})
	c = d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	registered.Store(d.r.writer.Head(c.sid, c.ctx).Revision)
	b := d.r.start("b", 1, replicaConfig{})
	d.r.standDown(b)
	other.Store(b)
	armed.Store(true)
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	select {
	case err := <-followed:
		if err != nil {
			t.Fatalf("the other replica's follow over the removal's commit: %v", err)
		}
	default:
		raw, _ := json.Marshal(answer)
		t.Fatalf("the removal was answered %s with no landing wait of a commit above the registration's revision %d, so no follow went over it", raw, registered.Load())
	}
	derived := derivedOf(t, request.Change, c)
	var seq uint64
	for _, record := range c.r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == derived {
			if record.Value.Change.Kind != listenerwire.CatchupChangeUnfollow {
				t.Fatalf("the record of %s at %d is a %s, want the removal's unfollow", derived, record.Seq, record.Value.Change.Kind)
			}
			seq = record.Seq
			break
		}
	}
	if seq == 0 {
		t.Fatalf("the head subject of %s holds no record of the removal's %s", c.ctx, derived)
	}
	if h := d.r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID == derived {
		t.Fatal("the head did not move on past the removal's commit, so the check read no moved head")
	}
	removedFrom(t, "the removal whose head moved on before its check", request, answer, 1, seq)
	if following(t, c, alphaTopic) || !following(t, c, betaTopic) {
		t.Error("after the removal and the other replica's follow C1 does not follow only the other topic")
	}
}

func TestDispatchsRemovalReadsAgainWhenAStaleHeadRefusesItsReadFence(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(betaTopic)
	older := headMessage(t, d.r, c)
	c.followed(alphaTopic)
	var reads atomic.Int64
	removalReads(t, d, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == older.Subject && read.Seq == 0 && reads.Add(1) == 1 {
			return older, nil
		}
		return leader()
	})
	before := fenceCounts(t, d.a.service, "dispatch_removal")
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	if following(t, c, alphaTopic) {
		t.Fatal("the removal answered while the context still follows the topic omitted by the older head")
	}
	removedFrom(t, "the removal after its stale head refused the fence", request, answer, 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, []string{betaTopic}))
	requireFenceCounts(t, d.a.service, "dispatch_removal", before, map[string]int64{"refused": 1})
	if reads.Load() < 2 {
		t.Errorf("the removal read the head %d times, want another read after the refused fence", reads.Load())
	}
}

func TestDispatchsRemovalEnumeratesAgainWhenItsSlotValidationIsRefused(t *testing.T) {
	var seam atomic.Pointer[olderListing]
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{HeadsListing: olderListings(&seam)}})
	first, added := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
	first.registered(alphaTopic)
	older, err := (&bus.Client{Conn: d.r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, slotSubject(t, rigSession))
	if err != nil {
		t.Fatal(err)
	}
	below := d.bucketLast()
	added.registered(alphaTopic)
	var slotReads atomic.Int64
	removalReads(t, d, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == older.Subject && read.Seq == 0 && slotReads.Add(1) == 1 {
			return older, nil
		}
		return leader()
	})
	listing := &olderListing{omit: catchuptest.HeadKey(t, added.sid, added.ctx), below: below}
	listing.left.Store(1)
	seam.Store(listing)
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	seam.Store(nil)
	if following(t, added, alphaTopic) {
		t.Fatal("the removal answered while the context omitted by the older slot record and listing still follows the topic")
	}
	removedFrom(t, "the removal after its slot validation was refused", request, answer, 2, max(
		unfollowedBy(t, first, derivedOf(t, request.Change, first), []string{alphaTopic}, nil),
		unfollowedBy(t, added, derivedOf(t, request.Change, added), []string{alphaTopic}, nil)))
	if slotReads.Load() < 2 || listing.listed.Load() < 2 || listing.answered.Load() != 1 {
		t.Errorf("the removal read the slot record %d times and listed %d times, %d older, want fresh reads after the refused validation", slotReads.Load(), listing.listed.Load(), listing.answered.Load())
	}
}

func TestDispatchsRemovalTakesNoListingBelowItsSlotAnchor(t *testing.T) {
	var seam atomic.Pointer[olderListing]
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{HeadsListing: olderListings(&seam)}})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	_, revision := slotMessage(t, d.r, rigSession)
	listing := &olderListing{omit: catchuptest.HeadKey(t, c.sid, c.ctx), below: revision - 1}
	listing.left.Store(2)
	seam.Store(listing)
	before := d.bucketLast()
	request := removal(rigSession, newChangeID(), alphaTopic)
	refusedRemoval(t, "the removal whose listings are below its slot anchor", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	seam.Store(nil)
	if after := d.bucketLast(); after != before || !following(t, c, alphaTopic) {
		t.Errorf("the removal with two stale listings moved the bucket from %d to %d or removed the follow", before, after)
	}
	if listing.listed.Load() != 2 {
		t.Errorf("the removal took %d listings below its slot anchor, want two", listing.listed.Load())
	}
	retry := again(request)
	removedFrom(t, "the retry with a current listing", retry, d.remove(retry), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
}

func TestDispatchsRemovalAnswersUnavailableWhenItsValidationIsUnanswered(t *testing.T) {
	for _, what := range []string{"the slot validation", "an unchanged head's fence"} {
		t.Run(what, func(t *testing.T) {
			d := newDispatchCase(t, rigConfig{}, replicaConfig{})
			c := d.r.contextOf(1, rigSession, 0)
			c.registered(betaTopic)
			subject := slotSubject(t, rigSession)
			if what == "an unchanged head's fence" {
				subject = fenceSubject(t, rigSession)
			}
			held := d.a.pinned.Withhold(subject, "")
			defer held.Release()
			before := d.r.writer.Head(c.sid, c.ctx)
			request := removal(rigSession, newChangeID(), alphaTopic)
			refusedRemoval(t, "the removal with "+what+" unanswered", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
			if after := d.r.writer.Head(c.sid, c.ctx); after.Revision != before.Revision || !following(t, c, betaTopic) {
				t.Errorf("the unanswered removal moved the unchanged head from %d to %d", before.Revision, after.Revision)
			}
		})
	}
}

func TestDispatchsRemovalOfANativeSessionWithNoContextsValidatesAnEmptySlotRecord(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	for _, what := range []string{"no slot record", "a deleted slot record"} {
		t.Run(what, func(t *testing.T) {
			request := removal(rigSession, newChangeID(), alphaTopic)
			removedFrom(t, "the removal with "+what, request, d.remove(request), 0, 0)
			slots, revision := slotRecord(t, d.r, rigSession)
			if revision == 0 || len(slots.Slots) != 0 || slots.Latch != nil {
				t.Errorf("the empty-session validation holds %+v at %d, want an empty slot record", slots, revision)
			}
			key, err := native.ContextSlotKey(rigSession)
			if err != nil {
				t.Fatal(err)
			}
			markKey(t, d.r, key)
		})
	}
}

func TestDispatchsRemovalReplacesItsEmptySlotBeforeARegistration(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal before any context registers", request, d.remove(request), 0, 0)
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	request = removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal after the first registration", request, d.remove(request), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
}

func TestDispatchsRemovalEnumeratesAgainWhenItsValidationAcknowledgementIsDuplicate(t *testing.T) {
	var listings atomic.Int64
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{HeadsListing: func(_ context.Context, _ string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		listings.Add(1)
		return list()
	}}})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(betaTopic)
	before := listings.Load()
	var duplicated atomic.Bool
	restore := catchup.PinnedClientForTest(d.a.service).AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := stream()
		if err == nil && write.Subject == slotSubject(t, rigSession) && duplicated.CompareAndSwap(false, true) {
			ack.Duplicate = true
		}
		return ack, err
	})
	t.Cleanup(restore)
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal whose first validation was a duplicate", request, d.remove(request), 0, 0)
	if !duplicated.Load() || listings.Load()-before != 2 {
		t.Errorf("the duplicate validation was flagged %t and removal enumerated %d times, want a second enumeration", duplicated.Load(), listings.Load()-before)
	}
}

func TestDispatchsRemovalKeepsItsSlotRecordsOriginalBytes(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(betaTopic)
	body, revision := slotMessage(t, d.r, rigSession)
	key, err := native.ContextSlotKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	d.r.writer.WriteKey(key, append([]byte(" \n"), body...), revision)
	validation := expectRemovalValidation(t, d, 0, c)
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal with a noncanonical slot encoding", request, d.remove(request), 0, 0)
	validation()
}

func TestDispatchsRemovalDoesNotCommitWhenStep2NoLongerFollowsANamedTopic(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	older := headMessage(t, d.r, c)
	c.unfollowed(alphaTopic)
	var answered atomic.Bool
	removalReads(t, d, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == older.Subject && read.Seq == 0 && answered.CompareAndSwap(false, true) {
			return older, nil
		}
		return leader()
	})
	validation := expectRemovalValidation(t, d, 0, c)
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal whose step 2 has no followed named topic", request, d.remove(request), 0, 0)
	validation()
	if !answered.Load() {
		t.Fatal("the removal never read the older head")
	}
}

func TestDispatchsRemovalDoesNotValidateAnUnreadableSlotRecord(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(betaTopic)
	slot := slotSubject(t, rigSession)
	removalReads(t, d, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == slot && read.Seq == 0 {
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	})
	before := d.bucketLast()
	request := removal(rigSession, newChangeID(), alphaTopic)
	refusedRemoval(t, "the removal whose listed slot record cannot be read", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	if after := d.bucketLast(); after != before {
		t.Errorf("the unreadable slot record moved the bucket from %d to %d", before, after)
	}
}

// Dispatch's removal makes every call of an attempt on the pinned connection standing at the
// attempt's start, its commits among them (R7: no attempt spans two connections). C0 follows alpha
// and C1, registered after it, follows beta; the removal of beta writes C0's read fence on its
// attempt's connection, and before that fence's acknowledgement reaches it the connection is cut and
// the replica dials its replacement. The attempt ends unavailable with its retry, and C1 still
// follows beta at its head's revision: no commit rests on the reads of the ended connection. Sent
// again, the removal runs on the replacement and unfollows beta in C1.
func TestDispatchsRemovalEndsUnavailableWhenItsPinnedConnectionIsReplaced(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c0, c1 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
	c0.registered(alphaTopic)
	c1.registered(betaTopic)
	attempt := catchup.PinnedClientForTest(d.a.service)
	fence := fenceSubject(t, rigSession)
	held, resume := make(chan struct{}), make(chan struct{})
	var armed, resumedOnce atomic.Bool
	armed.Store(true)
	resumed := func() {
		if resumedOnce.CompareAndSwap(false, true) {
			close(resume)
		}
	}
	t.Cleanup(attempt.AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := stream()
		if write.Subject == fence && armed.CompareAndSwap(true, false) {
			close(held)
			<-resume
		}
		return ack, err
	}))
	t.Cleanup(resumed)
	head := d.r.writer.Head(c1.sid, c1.ctx)
	request := removal(rigSession, newChangeID(), betaTopic)
	answer := d.sendAsync(encode(t, request))
	testwait.Receive(t, "C0's read fence on the attempt's pinned connection", held)
	d.a.pinned.Cut()
	d.a.pinned.Restore()
	testwait.Until(t, "the replica's replacement of its pinned connection", func() (bool, bool) {
		standing := catchup.PinnedClientForTest(d.a.service)
		replaced := standing != nil && standing != attempt && standing.Connected()
		return replaced, replaced
	})
	resumed()
	got := testwait.Receive(t, "the removal's answer once its pinned connection was replaced", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusedRemoval(t, "the removal whose pinned connection was replaced after its fence", request.RequestID, got.answer, listenerwire.CatchupRefusalUnavailable)
	if h := d.r.writer.Head(c1.sid, c1.ctx); h.Revision != head.Revision || !following(t, c1, betaTopic) {
		t.Fatalf("the removal whose pinned connection was replaced moved C1's head from %d to %d, want it still following %s", head.Revision, h.Revision, betaTopic)
	}
	retry := again(request)
	removedFrom(t, "the removal sent again on the replacement connection", retry, d.remove(retry), 1,
		unfollowedBy(t, c1, derivedOf(t, request.Change, c1), []string{betaTopic}, nil))
}

func expectRemovalValidation(t *testing.T, d *dispatchCase, maxLandingSyncs int, contexts ...*contextClient) func() {
	t.Helper()
	body, revision := slotMessage(t, d.r, rigSession)
	before := d.bucketLast()
	heads := make(map[string]uint64, len(contexts))
	for _, c := range contexts {
		heads[catchuptest.HeadKey(t, c.sid, c.ctx)] = d.r.writer.Head(c.sid, c.ctx).Revision
	}
	writes := &recorder[bus.StoredWrite]{}
	restore := catchup.PinnedClientForTest(d.a.service).AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if strings.HasPrefix(write.Subject, "$KV.") {
			writes.add(write)
		}
		return stream()
	})
	t.Cleanup(restore)
	return func() {
		t.Helper()
		restore()
		stored := writes.all()
		syncs := 0
		validations := 0
		fenced := map[string]int{}
		for _, write := range stored {
			switch write.Subject {
			case slotSubject(t, rigSession):
				validations++
				if !slices.Equal(write.Header["Nats-Expected-Last-Subject-Sequence"], []string{strconv.FormatUint(revision, 10)}) {
					t.Errorf("the slot validation expected %+v, want revision %d", write.Header, revision)
				}
			case fenceSubject(t, rigSession):
				expected := write.Header["Nats-Expected-Last-Subject-Sequence-Subject"]
				if len(expected) != 1 {
					t.Errorf("the fence names no single head subject: %+v", write)
					continue
				}
				at, ok := heads[expected[0]]
				if !ok || !slices.Equal(write.Header["Nats-Expected-Last-Subject-Sequence"], []string{strconv.FormatUint(at, 10)}) {
					t.Errorf("the fence has conditions %+v, want unchanged head %s at %d", write.Header, expected[0], at)
				}
				fenced[expected[0]]++
			case native.ContextSyncKeySubject:
				syncs++
			default:
				t.Errorf("the removal wrote %s, want only the slot validation, unchanged-head fences and bounded landing syncs", write.Subject)
			}
		}
		if syncs > maxLandingSyncs {
			t.Errorf("the removal sent %d landing syncs, want at most %d", syncs, maxLandingSyncs)
		}
		if len(stored) != len(contexts)+1+syncs {
			t.Errorf("the removal sent %d bucket writes, want one slot validation, %d unchanged-head fences and %d landing syncs: %+v", len(stored), len(contexts), syncs, stored)
		}
		onlyLandingSyncs(t, d.r, "the removal", before, slotSubject(t, rigSession), fenceSubject(t, rigSession))
		if validations != 1 {
			t.Errorf("the removal sent %d slot validations, want one", validations)
		}
		for _, c := range contexts {
			key := catchuptest.HeadKey(t, c.sid, c.ctx)
			if fenced[key] != 1 {
				t.Errorf("the removal fenced %s %d times, want once", key, fenced[key])
			}
			if h := d.r.writer.Head(c.sid, c.ctx); h.Revision != heads[key] {
				t.Errorf("the removal moved unchanged head %s from %d to %d", key, heads[key], h.Revision)
			}
		}
		after, at := slotMessage(t, d.r, rigSession)
		if !bytes.Equal(after, body) || at <= revision {
			t.Errorf("the validation holds %s at %d, want the original bytes %s stored again after %d", after, at, body, revision)
		}
		if after := d.bucketLast(); after != before+uint64(len(contexts)+1+syncs) {
			t.Errorf("the removal moved the bucket from %d to %d, want one slot validation, %d unchanged-head fences and %d landing syncs", before, after, len(contexts), syncs)
		}
	}
}

func removalBucketReads(t *testing.T, d *dispatchCase, before, pinnedBefore int) {
	t.Helper()
	if err := catchup.FlushForTest(testnats.Context(t), d.a.service); err != nil {
		t.Fatal(err)
	}
	for _, subject := range slices.Concat(d.a.subjects(t)[before:], d.a.pinnedSubjects(t)[pinnedBefore:]) {
		if strings.HasPrefix(subject, "$JS.API.") && strings.Contains(subject, catchuptest.ContextRecordsStream) {
			t.Errorf("the refused removal read the context bucket on %s", subject)
		}
	}
}
