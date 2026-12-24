//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Topic count must not change retirement's storage work or create a consumer for a followed topic.
// Each retirement's landing wait reads the store once the retirement's record has landed (the
// landingReading hook), and each window closes once the replica runs no handler and both its proxies
// have passed every publish of its three connections, so neither the source's delivery time nor a
// proxy's parse changes what a window holds. Each connection's requests are compared on their own,
// so work moved from one connection to the other, or added to either, shows. Each retirement's
// answering attempt reads the head key twice on its uncontended path, on both connections together:
// the read of its value, from which step 2 classifies, and R7's second look at the head key's
// revision once the evidence is read, which shows no write came between the evidence's reads. The
// replica's follower of the pass records is held before its first read (parkFollower), since its
// reads each second on the reconnecting connection are no retirement's.
func TestRetiringOneOr256TopicsSendsTheSameJetStreamRequestsAndNoConsumerRequest(t *testing.T) {
	r := newRig(t, rigConfig{})
	var retiring atomic.Pointer[contextClient]
	missed := make(chan error, 1)
	hooks := catchup.Hooks{LandingReading: func(ctx context.Context, _ string, revision uint64) {
		c := retiring.Load()
		if c == nil {
			return
		}
		if err := r.writer.AwaitLanded(ctx, c.sid, c.ctx, revision); err != nil {
			select {
			case missed <- err:
			default:
			}
		}
	}}
	parked := parkFollower(t, &hooks)
	a := r.start("a", 0, replicaConfig{hooks: hooks})
	parked()
	topics := make([]string, listenerwire.CatchupTopicsMax)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
	}
	one := r.contextOf(1, rigSession, 0)
	one.registered(topics[:1]...)
	many := r.contextOf(1, rigSession, 1)
	many.registered(topics...)
	pull := "$JS.API.CONSUMER.MSG.NEXT." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable
	retirementPull := "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + topology.CatchupRetirementsDurable
	retirement := func(c *contextClient) (reconnecting, pinned []string, records int) {
		t.Helper()
		key := catchuptest.HeadKey(t, c.sid, c.ctx)
		var headReads atomic.Int64
		count := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == catchuptest.ContextRecordsStream && read.Subject == key {
				headReads.Add(1)
			}
			return leader()
		}
		restorePinned := answerPinnedReads(t, a, count)
		restoreStore := catchup.AnswerStoreReadsForTest(a.service, count)
		before, pinnedBefore := len(a.subjects(t)), len(a.pinnedSubjects(t))
		retiring.Store(c)
		c.committed("the retirement of "+c.ctx, func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
			headReads.Store(0)
			return c.retireAs(change)
		})
		retiring.Store(nil)
		restoreStore()
		restorePinned()
		if reads := headReads.Load(); reads != 2 {
			t.Errorf("the retirement of %s read its head key %d times in its answering attempt, want 2", c.ctx, reads)
		}
		select {
		case err := <-missed:
			t.Fatalf("the landing wait of the retirement of %s read before its record landed: %v", c.ctx, err)
		default:
		}
		testwait.Until(t, "the replica to run no handler", func() (int64, bool) {
			running := catchup.HandlersRunning(a.service)
			return running, running == 0
		})
		if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
			t.Fatalf("flush the replica's connections: %v", err)
		}
		for _, subject := range a.subjects(t)[before:] {
			switch {
			case subject == pull || subject == retirementPull:
			case strings.HasPrefix(subject, "$JS.API."):
				reconnecting = append(reconnecting, subject)
			case subject == key:
				t.Errorf("the retirement of %s wrote its head key on the replica's reconnecting connection", c.ctx)
			}
		}
		for _, subject := range a.pinnedSubjects(t)[pinnedBefore:] {
			switch {
			case strings.HasPrefix(subject, "$JS.API."):
				pinned = append(pinned, subject)
			case subject == key:
				records++
			}
		}
		return reconnecting, pinned, records
	}
	oneReconnecting, onePinned, oneRecords := retirement(one)
	manyReconnecting, manyPinned, manyRecords := retirement(many)
	if !slices.Equal(oneReconnecting, manyReconnecting) {
		t.Errorf("on the reconnecting connection, retiring 1 topic sent %v and 256 topics sent %v; want identical JetStream requests", oneReconnecting, manyReconnecting)
	}
	if !slices.Equal(onePinned, manyPinned) {
		t.Errorf("on the pinned connection, retiring 1 topic sent %v and 256 topics sent %v; want identical JetStream requests", onePinned, manyPinned)
	}
	for _, request := range slices.Concat(oneReconnecting, manyReconnecting, onePinned, manyPinned) {
		if strings.HasPrefix(request, "$JS.API.CONSUMER.") {
			t.Errorf("a retirement sent the consumer request %s", request)
		}
	}
	if oneRecords != 1 || manyRecords != 1 {
		t.Errorf("the retirements published %d and %d records on their subjects on the pinned connection, want one each", oneRecords, manyRecords)
	}
}

// A retirement must not answer until the bucket's source has delivered its commit.
func TestARetirementAnswersOnceItsRecordIsStored(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	held := a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
	t.Cleanup(held.Release)
	request := listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}
	answers := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbRetire, encode(t, request))
	select {
	case got := <-answers:
		t.Fatalf("the retirement answered %+v (%v) before its record's store was acknowledged", got.answer, got.err)
	case <-held.Held():
	case <-testwait.Context(t).Done():
		t.Fatalf("the retirement's record was not stored before the test's deadline")
	}
	head := r.writer.Head(c.sid, c.ctx)
	if head.Revision != next || head.Value == nil || head.Value.Change.ID != request.Change {
		t.Fatalf("the head key holds %+v, want retirement %s at revision %d", head, request.Change, next)
	}
	held.Release()
	got := testwait.Receive(t, "the retirement's answer", answers)
	if got.err != nil {
		t.Fatalf("the retirement's answer: %v", got.err)
	}
	landed := r.writer.Landed(c.sid, c.ctx, head.Revision)
	if seq := stored(t, "the retirement", got.answer.Result, got.answer.Refusal); seq != landed {
		t.Errorf("the retirement answered %d, want its sourced record's %d", seq, landed)
	}
}

// With the bucket's source held while each retirement waits for its record, neither the retirement
// of the context that follows 1 topic nor that of the one that follows 256 topics answers success
// before its record has landed ((23) seventh run). Each answers unavailable once landing_wait passes,
// and so does the retirement sent again under its own change id while its record is still held,
// with no second commit. Its third request, sent once the source resumed and its record landed,
// answers its commit answer, at its record's position under the registration's pair and watermark,
// and writes nothing.
func TestARetirementWhoseRecordIsHeldAnswersNoSuccessBeforeItLands(t *testing.T) {
	const landingWait = 250 * time.Millisecond
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=" + landingWait.String()}})
	topics := make([]string, listenerwire.CatchupTopicsMax)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
	}
	one := r.contextOf(1, rigSession, 0)
	many := r.contextOf(1, rigSession, 1)
	for _, run := range []struct {
		c            *contextClient
		registration listenerwire.CatchupRegisterResult
	}{{one, one.registered(topics[:1]...)}, {many, many.registered(topics...)}} {
		c := run.c
		before := r.writer.Head(c.sid, c.ctx).Revision
		pauseHeadSource(t, r, 1)
		change := newChangeID()
		result, refusal := c.retireAs(change)
		contextRefusedAs(t, "the retirement whose record the held source keeps from landing", native.ContextRefusalUnavailable, result, refusal)
		head := r.writer.Head(c.sid, c.ctx)
		if head.Revision == before || head.Value == nil || head.Value.Change.ID != change {
			t.Fatalf("the held retirement of %s left the head %+v, want its commit", c.ctx, head)
		}
		sent := time.Now()
		result, refusal = c.retireAs(change)
		if refused := contextRefusedAs(t, "the retirement sent again while its record is held", native.ContextRefusalUnavailable, result, refusal); refused.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("the retirement of %s sent again while its record is held answered %+v, want the one-second retry", c.ctx, refused)
		}
		if waited := time.Since(sent); waited < landingWait {
			t.Errorf("the retirement of %s sent again while its record is held answered after %s, before landing_wait %s passed", c.ctx, waited, landingWait)
		}
		if again := r.writer.Head(c.sid, c.ctx); again.Revision != head.Revision {
			t.Errorf("the retirement of %s sent again while its record is held moved the head from its commit at %d to %d", c.ctx, head.Revision, again.Revision)
		}
		resumeHeadSource(t, r, 1)
		landed := r.writer.Landed(c.sid, c.ctx, head.Revision)
		last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		result, refusal = c.retireAs(change)
		stored(t, "the third request of the retirement once its record landed", result, refusal)
		want := run.registration.Commit
		want.Change, want.Seq = change, landed
		if !sameCommit(*result, want) {
			t.Errorf("the third request of the retirement of %s answered %+v, want its commit answer %+v", c.ctx, *result, want)
		}
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != last {
			t.Errorf("the third request of the retirement of %s moved the bucket's last sequence from %d to %d", c.ctx, last, after)
		}
	}
}

// bucketStores runs change against replica a, the rig's one replica, and answers how many times a
// published on each key of envoy_context_records meanwhile, on both its connections, read once it
// runs no handler and its proxies have passed every publish. It leaves out h.sync, which a landing
// wait whose record is slow to land puts.
func bucketStores(t *testing.T, a *replica, change func()) map[string]int {
	t.Helper()
	before, pinnedBefore := len(a.subjects(t)), len(a.pinnedSubjects(t))
	change()
	testwait.Until(t, "the replica to run no handler", func() (int64, bool) {
		running := catchup.HandlersRunning(a.service)
		return running, running == 0
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	stores := map[string]int{}
	for _, subject := range slices.Concat(a.subjects(t)[before:], a.pinnedSubjects(t)[pinnedBefore:]) {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") && subject != native.ContextSyncKeySubject {
			stores[subject]++
		}
	}
	return stores
}

// admissionCount is admission's count of the registered contexts of session sid other than cid, read
// by replica a.
func admissionCount(t *testing.T, a *replica, sid, cid string) int {
	t.Helper()
	n, err := catchup.AdmissionCountForTest(testnats.Context(t), a.service, sid, cid)
	if err != nil {
		t.Fatalf("admission's count of the contexts of %s beside %s: %v", sid, cid, err)
	}
	return n
}

// sameTail reports whether two tail results answer the same in every field but the time the tail
// was captured at.
func sameTail(a, b listenerwire.CatchupTailResult) bool {
	x, y := a.Registration, b.Registration
	return a.MailboxStreamID == b.MailboxStreamID && a.TailSeq == b.TailSeq && a.PredecessorMail == b.PredecessorMail &&
		(a.RestoredThrough == nil) == (b.RestoredThrough == nil) && (a.RestoredThrough == nil || *a.RestoredThrough == *b.RestoredThrough) &&
		x.Change == y.Change && x.Seq == y.Seq && x.Stream == y.Stream && x.Watermark.MailboxStreamID == y.Watermark.MailboxStreamID &&
		x.Watermark.Seq == y.Watermark.Seq && x.Watermark.At.Equal(y.Watermark.At) && x.AccountedSeq == y.AccountedSeq && x.AccountedAt.Equal(y.AccountedAt)
}

// On a context of 256 topics each change stores only what its commit needs (case 6): a follow of
// one topic stores that topic's text, its follower index key, its commit and the one charge of the
// context's byte budget that its new keys take, and the unfollow of that topic and the context's
// retirement, which store no new key, each store their commit alone. The text and the staged
// part of a registration in parts that never sent its manifest, and a text that no change stored,
// stay in the bucket and change neither the tail check's answer nor admission's count of the
// session's registered contexts.
func TestEachChangeOfA256TopicContextStoresOnlyWhatItsCommitNeeds(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	topics := make([]string, listenerwire.CatchupTopicsMax)
	digests := make([]string, len(topics))
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
		digest, err := native.TopicDigest(topics[i])
		if err != nil {
			t.Fatal(err)
		}
		digests[i] = digest
	}
	slices.Sort(digests)
	c := r.contextOf(1, rigSession, 0)
	c.registered(topics[:len(topics)-1]...)
	other := contextIDOf(t, rigSession, 1)
	tail := registeredTail(t, "the tail check before the stray keys", c.tailCheck())
	if count := admissionCount(t, a, c.sid, other); count != 1 {
		t.Fatalf("admission's count holds %d contexts of the session, want the registered context alone", count)
	}

	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	stray, err := listenerwire.EncodeCatchupTopicText("notifications.team.stray")
	if err != nil {
		t.Fatal(err)
	}
	sendContextPart(c, listenerwire.CatchupVerbRegister, newChangeID(),
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: stray},
		native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: 0, Bytes: parts[0]})
	orphanText(t, r, c.ctx, "notifications.team.orphan")
	if again := registeredTail(t, "the tail check beside the stray keys", c.tailCheck()); !sameTail(again, tail) {
		t.Errorf("beside the stray keys the tail check answered %+v, want %+v as before them", again, tail)
	}
	if count := admissionCount(t, a, c.sid, other); count != 1 {
		t.Errorf("beside the stray keys admission's count holds %d contexts of the session, want 1 as before them", count)
	}

	followed := topics[len(topics)-1]
	digest, err := native.TopicDigest(followed)
	if err != nil {
		t.Fatal(err)
	}
	text, err := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	head := catchuptest.HeadKey(t, c.sid, c.ctx)
	follower, _ := indexKeysOf(t, c, followed, false)
	budget := "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c)
	if stores := bucketStores(t, a, func() { c.followed(followed) }); !maps.Equal(stores, map[string]int{text: 1, "$KV." + native.ContextRecordsBucket + "." + follower: 1, head: 1, budget: 1}) {
		t.Errorf("the follow of one topic stored %v, want its text, its follower index key, its commit and its byte budget's charge once each", stores)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || !slices.Equal(h.Value.Follows, digests) {
		t.Errorf("the follow left the head %+v, want it following the 256 topics and no stray one", h)
	}
	if stores := bucketStores(t, a, func() { c.unfollowed(followed) }); !maps.Equal(stores, map[string]int{head: 1}) {
		t.Errorf("the unfollow of one topic stored %v, want its commit once", stores)
	}
	if stores := bucketStores(t, a, func() { c.retired() }); !maps.Equal(stores, map[string]int{head: 1}) {
		t.Errorf("the retirement stored %v, want its commit once", stores)
	}
}
