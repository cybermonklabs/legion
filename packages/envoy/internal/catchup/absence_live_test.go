//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// answerPinnedReads makes answer answer each stream message get replica a makes on its pinned
// connection, until the function it returns, or the test's end, puts the leader back.
func answerPinnedReads(t *testing.T, a *replica, answer bus.StreamReadAnswer) func() {
	t.Helper()
	pinned := catchup.PinnedClientForTest(a.service)
	if pinned == nil {
		t.Fatalf("replica %s holds no pinned connection", a.name)
	}
	var once sync.Once
	restore := pinned.AnswerStreamReadsForTest(answer)
	put := func() { once.Do(restore) }
	t.Cleanup(put)
	return put
}

// missPinnedReads answers each stream message get replica a makes on its pinned connection that
// miss matches with "no message", as a leader that lost its quorum answers it, and every other with
// the leader's answer, until the function it returns, or the test's end, puts the leader back. It
// counts the reads it answered so.
func missPinnedReads(t *testing.T, a *replica, miss func(bus.StreamRead) bool) (*atomic.Int64, func()) {
	t.Helper()
	missed := &atomic.Int64{}
	put := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if miss(read) {
			missed.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	return missed, put
}

// recordsAt matches a read of ENVOY_NOTIFICATIONS by sequence alone (MessageAt) at one of seqs.
func recordsAt(seqs ...uint64) func(bus.StreamRead) bool {
	return func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == "" && slices.Contains(seqs, read.Seq)
	}
}

// recordsOf is the sequence of each record of c's head subject whose head names change.
func recordsOf(t *testing.T, r *rig, c *contextClient, change string) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == change {
			seqs = append(seqs, record.Seq)
		}
	}
	if len(seqs) == 0 {
		t.Fatalf("the head subject of %s holds no record of the change %s", c.ctx, change)
	}
	return seqs
}

// untilWallClock waits until the wall clock reaches at.
func untilWallClock(t *testing.T, at time.Time) {
	t.Helper()
	testwait.Until(t, "the wall clock to reach "+at.Format(time.StampMilli), func() (bool, bool) {
		due := !time.Now().Before(at)
		return due, due
	})
}

// firstSequenceAboveOne purges ENVOY_NOTIFICATIONS through a notification it stores now, so the
// stream's first sequence is above 1, as it is once any record has left by age: with no recovery
// record, the second reading of a retirement's age then shows any retirement whose record is gone
// as more than 72 hours old.
func firstSequenceAboveOne(t *testing.T, r *rig) {
	t.Helper()
	seq := r.writer.Notification("notifications.github.acme.absence.first", []byte("leaves before any context record"))
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(seq+1)); err != nil {
		t.Fatal(err)
	}
	if first := r.streamInfo(bus.Stream).State.FirstSeq; first <= 1 {
		t.Fatalf("ENVOY_NOTIFICATIONS's first sequence is %d after the purge, want above 1", first)
	}
}

// C4: a registration's retry whose indexed records answer "no message" answers unavailable and
// commits nothing over the registration that replaced it, since "no message" proves no absence.
// Once the stream's first sequence, read after the miss, is above each of its records, the retry is
// not committed, and it is applied against the registration in force.
func TestARegistrationRetryWhoseRecordAnswersNoMessageIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	admitted(t, "the first registration", answer)
	replaced := c.registered(betaTopic)
	records := recordsOf(t, r, c, request.Change)
	missed, restore := missPinnedReads(t, a, recordsAt(records...))
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := c.registerWith(retryOf(request))
	if retry.Refusal == nil || retry.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("the retry of %s, whose records at %v answered no message, was answered %+v, want unavailable", request.Change, records, retry)
	}
	if missed.Load() == 0 {
		t.Fatal("the retry read none of its records by sequence")
	}
	committedNothing(t, r, c, "the retry whose records answered no message", revision, before)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != replaced.Commit.Change {
		t.Fatalf("the head after the retry is %+v, want the registration %s that replaced the retried one", h, replaced.Commit.Change)
	}
	restore()

	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	var purged atomic.Bool
	purgeErr := make(chan error, 1)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if recordsAt(records...)(read) && purged.CompareAndSwap(false, true) {
			purgeErr <- stream.Purge(ctx, jetstream.WithPurgeSequence(records[len(records)-1]+1))
		}
		return leader()
	})
	again := admitted(t, "the retry once the stream's first sequence passed its records", c.registerWith(retryOf(request)))
	if !purged.Load() {
		t.Fatal("the retry read none of its records by sequence")
	}
	if err := <-purgeErr; err != nil {
		t.Fatal(err)
	}
	if h := r.writer.Head(c.sid, c.ctx); again.Commit.Change != request.Change || h.Value == nil || h.Value.Registration.ID != request.Change {
		t.Fatalf("the retry whose records left the stream answered %+v and left the head %+v, want %s applied again", again.Commit, h, request.Change)
	}
}

// C5: a follow's, an unfollow's or a retirement's retry whose own record answers "no message"
// answers unavailable and is not applied again: a follow does not bring back a topic a later
// unfollow took away, and a retirement does not retire the registration that came after it.
func TestAChangeRetryWhoseRecordAnswersNoMessageIsUnavailable(t *testing.T) {
	for _, row := range []struct {
		name string
		// change commits a change of c, then a later change that a retry applied again would undo,
		// and answers the change's id and its retry.
		change func(t *testing.T, c *contextClient) (string, func() (*native.ContextCommitAnswer, *native.ContextRefusal))
		// undone reports how the retry applied again would leave c's head.
		undone func(h catchuptest.StoredHead) bool
	}{
		{"a follow that a later unfollow took away", func(t *testing.T, c *contextClient) (string, func() (*native.ContextCommitAnswer, *native.ContextRefusal)) {
			change := newChangeID()
			result, refusal := c.followAs(change, betaTopic)
			stored(t, "the follow", result, refusal)
			c.unfollowed(betaTopic)
			return change, func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.followAs(change, betaTopic) }
		}, func(h catchuptest.StoredHead) bool {
			digest, _ := native.TopicDigest(betaTopic)
			return h.Value == nil || slices.Contains(h.Value.Follows, digest)
		}},
		{"a retirement that a later registration replaced", func(t *testing.T, c *contextClient) (string, func() (*native.ContextCommitAnswer, *native.ContextRefusal)) {
			change := newChangeID()
			result, refusal := c.retireAs(change)
			stored(t, "the retirement", result, refusal)
			c.registered(betaTopic)
			return change, func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.retireAs(change) }
		}, func(h catchuptest.StoredHead) bool {
			return h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRegistered
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			change, retry := row.change(t, c)
			records := recordsOf(t, r, c, change)
			missed, _ := missPinnedReads(t, a, recordsAt(records...))
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			result, refusal := retry()
			contextRefusedAs(t, "the retry whose own record answered no message", native.ContextRefusalUnavailable, result, refusal)
			if missed.Load() == 0 {
				t.Fatal("the retry read none of its records by sequence")
			}
			committedNothing(t, r, c, "the retry whose own record answered no message", revision, before)
			if h := r.writer.Head(c.sid, c.ctx); row.undone(h) {
				t.Fatalf("the retry left the head %+v, the later change undone", h)
			}
		})
	}
}

// C1: a fenced store of a context's key whose read of the head key, after the bucket stream's last
// sequence G, answers "no message" stores nothing: the bus has no atomic batch to store the key
// with a rewrite of the head, so the store refuses where the head read proves no live head. A
// follow's text store is the fenced store, and the follow is refused with the text unstored.
func TestAFencedStoreWhoseHeadReadAnswersNoMessageStoresNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	var headReads atomic.Int64
	// The follow's first read of the head key decides it has a registration; its second is the
	// fenced store's, after G.
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == headKey && headReads.Add(1) == 2
	})
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal := c.followAs(newChangeID(), betaTopic)
	if result != nil || refusal == nil {
		t.Fatalf("the follow whose fenced store read no head was answered %+v, %+v; want a refusal", result, refusal)
	}
	if missed.Load() != 1 {
		t.Fatalf("%d reads of the head key answered no message, want the fenced store's one", missed.Load())
	}
	if msg, held := collectionKey(t, r, collectionTopic(t, c.ctx, betaTopic)); held {
		t.Fatalf("the fenced store whose head read answered no message stored the text: %+v", msg)
	}
	committedNothing(t, r, c, "the follow whose fenced store read no head", revision, before)
}

// C9: an owner's retirement whose read of the head key answers "no message", or the answer of a
// copy that is behind, at a revision below the one it names, is retried: it is void only on a
// revision above the named one, or on the named one holding no registration. Once the read answers
// the leader's head, the retirement commits.
func TestAnOwnerRetirementWhoseHeadReadsNoMessageOrALowerRevisionIsRetried(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(bus.SubjectMessage) (bus.SubjectMessage, error)
	}{
		{"no message", func(bus.SubjectMessage) (bus.SubjectMessage, error) { return bus.SubjectMessage{}, noMessage }},
		{"a lower revision", func(msg bus.SubjectMessage) (bus.SubjectMessage, error) {
			msg.Sequence--
			return msg, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			head := r.writer.Head(c.sid, c.ctx)
			headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
			const behind = 2
			var answered atomic.Int64
			answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				msg, err := leader()
				if err != nil || read.Stream != catchuptest.ContextRecordsStream || read.Subject != headKey || answered.Load() >= behind {
					return msg, err
				}
				answered.Add(1)
				return row.answer(msg)
			})
			request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: head.Revision}
			seq := r.writer.Notification(native.RetirementRequestSubject(0), encode(t, request))
			consumer, err := r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the owner's retirement to be acknowledged", func() (uint64, bool) {
				info, err := consumer.Info(testnats.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				return info.AckFloor.Stream, info.AckFloor.Stream >= seq
			})
			if answered.Load() == 0 {
				t.Fatal("no read of the head key was answered in the leader's place")
			}
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Retirement == nil || h.Value.Retirement.Revision != head.Revision {
				t.Fatalf("after its head reads answered %s, the owner's retirement of revision %d left the head %+v, want it retired", row.name, head.Revision, h)
			}
		})
	}
}

// K8 and the expiry fallback's bypass: a landing that reads no record of a head proves it landed and
// names no position, never one that is gone. An unconfirmed registration whose landing reads no
// record, and whose own record answers "no message" at its sequence, is confirmed at the pair the
// resolver gives from the head subject's records, its own record with a witness, and never at the
// stream's first sequence, which only the resolver's sixth row gives. Admission's count of a new
// sibling context confirms it.
func TestAnUnconfirmedRegistrationWhoseLandingReadsNoRecordIsConfirmedAtTheResolversPair(t *testing.T) {
	r := newRig(t, rigConfig{})
	u := r.contextOf(1, rigSession, 0)
	_, _, cut := committedBeforeReplicaLoss(t, r, u)
	a := r.start("a", 0, replicaConfig{})
	subject := u.contextSubject()
	var records []uint64
	for _, record := range r.writer.Records(u.sid, u.ctx) {
		records = append(records, record.Seq)
	}
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && (read.Subject == subject && read.Seq == 0 || read.Subject == "" && slices.Contains(records, read.Seq))
	})
	r.contextOf(1, rigSession, 1).registered(alphaTopic)
	if missed.Load() == 0 {
		t.Fatal("no read of the unconfirmed registration's records answered no message")
	}
	h := r.writer.Head(u.sid, u.ctx)
	stream := r.writer.RegistrationStream()
	if h.Value == nil || h.Value.Registration.Seq == nil {
		t.Fatalf("admission's count left the registration unconfirmed: %+v", h)
	}
	if got := *h.Value.Registration.Seq; got != cut || h.Value.Registration.Stream != stream {
		t.Fatalf("admission's count confirmed the registration at %d of %s, want its own record at %d of %s", got, h.Value.Registration.Stream, cut, stream)
	}
	if w := h.Value.Registration.Witness; w == nil || w.Seq != cut || w.Stream != stream {
		t.Fatalf("admission's count confirmed the witness %+v, want the registration's own record at %d of %s", w, cut, stream)
	}
}

// The first watermark: a registration's earlier context whose head records answer "no message" is
// not left out, and the computation answers unavailable. E registers, N registers, E registers
// again, so E's head key names a registration after N's but E's head subject holds a head stored
// before N's pair, and E's watermark is older than N's captured one. N's retry, whose reads of E's
// head subject answer no message, is unavailable; once they answer, it takes E's watermark.
func TestAFirstWatermarkWhoseEarlierContextAnswersNoMessageIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	e, n := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	e.registered(alphaTopic)
	answer, request := n.admit(n.registerRequest(alphaTopic))
	first := admitted(t, "N's registration", answer)
	e.registered(betaTopic)
	older := first.Commit.Watermark.At.Add(-time.Hour)
	r.writer.Position(e.sid, e.ctx, native.NativePosition{MailboxStreamID: first.MailboxStreamID, AccountedSeq: first.Commit.Watermark.Seq, AccountedAt: older})
	subject := e.contextSubject()
	missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0
	})
	retry := n.registerWith(retryOf(request))
	if retry.Refusal == nil || retry.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("N's retry, whose reads of E's head subject answered no message, was answered %+v, want unavailable", retry)
	}
	if missed.Load() == 0 {
		t.Fatal("N's retry read none of E's head subject")
	}
	restore()
	again := admitted(t, "N's retry once E's head subject answers", n.registerWith(retryOf(request)))
	if !again.AccountedAt.Equal(older) || again.AccountedSeq != first.Commit.Watermark.Seq {
		t.Fatalf("N's retry took the first watermark %d at %s, want E's %d at %s", again.AccountedSeq, again.AccountedAt, first.Commit.Watermark.Seq, older)
	}
}

// K9: a landing reads both streams' recovery chains again after its record read, and any change
// answers unavailable, so no record decides under a chain the streams no longer hold. The bucket's
// recovery record is written after the landing's first read of the chains and before its read of
// the head subject; that landing is unavailable, and the next, under the chain it then reads before
// and after, lands at the record.
func TestALandingWhoseRecoveryChainChangesAcrossItsRecordReadIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	var watched atomic.Uint64
	written := make(chan error, 1)
	restoreBucketChain := func(ctx context.Context, boundary uint64) error {
		previous := r.writer.ContextRecordsIdentity()
		stream, err := r.js.Stream(ctx, catchuptest.ContextRecordsStream)
		if err != nil {
			return err
		}
		info, err := stream.Info(ctx)
		if err != nil {
			return err
		}
		config := info.Config
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		const identity = "test-written-bucket-epoch-1"
		record, err := listenerwire.EncodeCatchup(listenerwire.CatchupBucketRecoveryRecord{
			RecoveryID: "test-written-bucket-recovery", PreviousStreamID: previous, StreamID: identity, RestoredThrough: boundary, Epoch: 1, SyncCompleted: true,
		})
		if err != nil {
			return err
		}
		config.Metadata[bus.StreamIDMetadataKey] = identity
		config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
		if _, err := r.js.UpdateStream(ctx, config); err != nil {
			return err
		}
		for {
			status, err := (&bus.Client{Conn: r.operator}).StreamStatus(ctx, catchuptest.ContextRecordsStream, "")
			if err != nil {
				return err
			}
			if status.ID == identity {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	hooks := catchup.Hooks{LandingReading: func(ctx context.Context, _ string, revision uint64) {
		if revision != 0 && watched.CompareAndSwap(revision, 0) {
			written <- restoreBucketChain(ctx, revision-1)
		}
	}}
	a := r.start("a", 0, replicaConfig{hooks: hooks})
	cid := contextIDOf(t, rigSession, 0)
	revision := r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
	seq := r.writer.Landed(rigSession, cid, revision)
	watched.Store(revision)
	landed, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("the landing read the head subject without the test changing the bucket's recovery chain first")
	}
	if err == nil {
		t.Fatalf("the landing whose bucket recovery chain changed before its record read landed at %d, stale %v; want unavailable", landed, stale)
	}
	landed, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
	if err != nil || stale || landed != seq {
		t.Fatalf("the landing under an unchanged chain answered %d, stale %v, %v; want the record at %d", landed, stale, err, seq)
	}
}

// G2: admission's count leaves a young retirement whose record reads answer "no message". A context
// is registered, and retired more than a few seconds later, and the replica's clock moved so its
// authority part is more than 72 hours old and its retirement less; ENVOY_NOTIFICATIONS's first
// sequence is above 1. A new sibling's registration runs the count, whose reads of the retired
// context's head subject answer no message, so it collects that context in a pass of its own. That
// pass dates the retirement only by a record it finds or by the head key's own last message, so it
// keeps the head and the part. The sibling's first watermark reads the same head subject, so its
// answer may be unavailable.
func TestAdmissionsCountKeepsAYoungRetirementWhoseRecordAnswersNoMessage(t *testing.T) {
	const apart = 8 * time.Second
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	firstSequenceAboveOne(t, r)
	retired := r.contextOf(1, rigSession, 0)
	retired.registered()
	untilWallClock(t, time.Now().Add(apart))
	retired.retired()
	retirement := landedHead(t, r, retired)
	clock.offset.Store(int64(72*time.Hour - apart/2))
	subject := retired.contextSubject()
	var records []uint64
	for _, record := range r.writer.Records(retired.sid, retired.ctx) {
		records = append(records, record.Seq)
	}
	var landingMissed atomic.Int64
	missPinnedReads(t, a, func(read bus.StreamRead) bool {
		if read.Stream == bus.Stream && read.Subject == subject && read.Seq == 0 {
			landingMissed.Add(1)
		}
		return read.Stream == bus.Stream && (read.Subject == subject || read.Subject == "" && slices.Contains(records, read.Seq))
	})
	sibling := r.contextOf(1, rigSession, 1)
	answer, _ := sibling.admit(sibling.registerRequest())
	if landingMissed.Load() == 0 {
		t.Fatalf("the sibling's registration, answered %+v, read no newest record of the retired context's head subject: its count did not run", answer)
	}
	if h := r.writer.Head(retired.sid, retired.ctx); h.Revision != retirement.Revision || h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired {
		t.Fatalf("the count collected the young retirement whose record reads answered no message: the head is %+v, want the retirement at %d", h, retirement.Revision)
	}
	authority, err := native.ContextAuthorityKey(retired.sid, retired.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	collectionPresent(t, r, authority)
}

// G3: a pass dates a retirement whose record reads answer "no message" only by the head key's own
// last message, never by ENVOY_NOTIFICATIONS's first sequence, which says nothing of a record a
// read missed. On a collector whose deletion age is 4 seconds, a context's keys are older than that
// and its retirement younger, and the stream's first sequence is above 1: the pass keeps the keys
// and the head. Once the head key's own last message is older than the deletion age, a pass whose
// reads still miss collects the context.
func TestARetirementWhoseRecordAnswersNoMessageIsDatedOnlyByItsHeadKey(t *testing.T) {
	const deleteAge = 4 * time.Second
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	firstSequenceAboveOne(t, r)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	untilWallClock(t, time.Now().Add(deleteAge+time.Second))
	c.retired()
	retirement := landedHead(t, r, c)
	subject := c.contextSubject()
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0
	})
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{Refresh: time.Second, Delete: deleteAge})
	collectionPass(t, collector)
	if missed.Load() == 0 {
		t.Fatal("the pass read none of the retired context's head subject")
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != retirement.Revision {
		t.Fatalf("the pass over the young retirement whose record reads answered no message wrote its head: %+v, want the retirement at %d", h, retirement.Revision)
	}
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := collectionTopic(t, c.ctx, alphaTopic)
	collectionPresent(t, r, authority)
	collectionPresent(t, r, text)
	untilWallClock(t, time.Now().Add(deleteAge+time.Second))
	collectionPass(t, collector)
	collectionDeleted(t, r, authority, "72h")
	collectionDeleted(t, r, text, "72h")
	headMarked(t, r, c.ctx)
}

// G4: the read of the topics a commit of the last 72 hours touched reaches the head subject's last
// record, read first. A context follows a topic, and unfollows it some seconds later; with the
// replica's clock moved, the topic's text is more than 72 hours old and the unfollow less, so the
// unfollow keeps the text. A pass whose read of the head subject answers "no message" past the
// follow's record does not reach the unfollow, and keeps the text.
func TestATouchedReadThatStopsBelowTheLastRecordKeepsTheText(t *testing.T) {
	const apart = 8 * time.Second
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	followed := c.followed(betaTopic)
	untilWallClock(t, time.Now().Add(apart))
	c.unfollowed(betaTopic)
	landedHead(t, r, c)
	clock.offset.Store(int64(72*time.Hour - apart/2))
	subject := c.contextSubject()
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq > followed
	})
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	err := attempt.Collect(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass read none of the head subject past the follow's record at %d: %v", followed, err)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}

// G8: the head delete counts a listed key whose read answers "no message" as holding a value, so the
// head stays. A retired context's keys are collected, and a key is stored under it after the pass's
// scan; the head delete's read of that key answers no message, and the head keeps its collection
// record.
func TestAHeadDeleteWhoseKeyReadAnswersNoMessageKeepsTheHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	c.registered("notifications.test.absence.retired")
	c.retired()
	clock.advance(73 * time.Hour)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}), c.ctx)
	if err := attempt.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	collected := r.writer.Head(c.sid, c.ctx)
	if collected.Value == nil || collected.Value.Collect == nil {
		t.Fatalf("the collection left the head %+v, want its collection record", collected)
	}
	r.writer.Landed(c.sid, c.ctx, collected.Revision)
	key := orphanText(t, r, c.ctx, "notifications.test.absence.stored.after.the.scan")
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == "$KV."+native.ContextRecordsBucket+"."+key
	})
	if err := attempt.DeleteHeads(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if missed.Load() == 0 {
		t.Fatal("the head delete read none of the key stored after the scan")
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != collected.Revision {
		t.Fatalf("the head delete whose read of a held key answered no message left the head %+v, want the collection record at %d", h, collected.Revision)
	}
	collectionPresent(t, r, key)
}
