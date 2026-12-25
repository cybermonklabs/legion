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

func recordsAt(seqs ...uint64) func(bus.StreamRead) bool {
	return func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == "" && slices.Contains(seqs, read.Seq)
	}
}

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

func untilWallClock(t *testing.T, at time.Time) {
	t.Helper()
	testwait.Until(t, "the wall clock to reach "+at.Format(time.StampMilli), func() (bool, bool) {
		due := !time.Now().Before(at)
		return due, due
	})
}

func TestARegistrationRetryWhoseRecordAnswersNoMessageAnswersRegistrationMoved(t *testing.T) {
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
	revision, before = r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	again := c.registerWith(retryOf(request))
	if !purged.Load() {
		t.Fatal("the retry read none of its records by sequence")
	}
	if err := <-purgeErr; err != nil {
		t.Fatal(err)
	}
	// The retried registration acknowledged its challenge, and once its records have left the stream
	// step 2 finds its change nowhere, over a context that the later registration keeps registered.
	registrationMoved(t, "the retry once the stream's first sequence passed its records", request.Change, again)
	committedNothing(t, r, c, "the retry once the stream's first sequence passed its records", revision, before)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != replaced.Commit.Change {
		t.Fatalf("the head after the retry whose records left the stream is %+v, want the registration %s that replaced the retried one", h, replaced.Commit.Change)
	}
}

// A retry of a registration whose own record has left while its confirmation, a record that repeats
// it, stays is found nowhere (R7: "a record that only repeats the change, such as a confirmation,
// ... is not its own"): over the later registration that replaced it, the retry answers
// registration_moved and commits nothing, in each form that binds a registration to the state it
// replaces, an acknowledged registration and one that names its expected change. The test purges
// ENVOY_NOTIFICATIONS below the retried registration's confirmation once the later registration
// has replaced it.
func TestARetryOfARegistrationWhoseOwnRecordLeftBeforeItsConfirmationIsMoved(t *testing.T) {
	for _, form := range []string{"acknowledges", "expects_change"} {
		t.Run(form, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			var request listenerwire.CatchupRegisterRequest
			if form == "acknowledges" {
				var answer registrationReply
				answer, request = c.admit(c.registerRequest(alphaTopic))
				admitted(t, "the acknowledged registration", answer)
			} else {
				first := c.registered(alphaTopic)
				request = c.registerRequest(betaTopic)
				request.ExpectsChange = new(first.Commit.Change)
				admitted(t, "the registration that names its expected change", c.registerWith(request))
			}
			replaced := c.registered(gammaTopic)
			var own, confirmation uint64
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				switch {
				case record.Value == nil || record.Value.Change.ID != request.Change:
				case own == 0:
					own = record.Seq
				case confirmation == 0 && record.Value.Registration.ContextRetirementPair != nil:
					confirmation = record.Seq
				}
			}
			if own == 0 || confirmation == 0 {
				t.Fatalf("the head subject holds the registration %s's own record at %d and its confirmation at %d, want both", request.Change, own, confirmation)
			}
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(confirmation)); err != nil {
				t.Fatal(err)
			}
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			again := c.registerWith(retryOf(request))
			registrationMoved(t, "the retry whose own record left before its confirmation", request.Change, again)
			committedNothing(t, r, c, "the retry whose own record left before its confirmation", revision, before)
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != replaced.Commit.Change {
				t.Fatalf("the head after the retry is %+v, want the registration %s that replaced the retried one", h, replaced.Commit.Change)
			}
		})
	}
}

func TestAChangeRetryWhoseRecordAnswersNoMessageIsUnavailable(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(t *testing.T, c *contextClient) (string, func() (*native.ContextCommitAnswer, *native.ContextRefusal))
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

// fencedStoreFollow registers a context of the rig's session to alpha and answers the rig, its
// replica, the context, the seam's count of the reads it answered "no message" and whether the
// replica refused the follow's first send of beta's batch. A fenced store sends its first batch
// under the head its step read, with no read of the head of its own, so the replica refuses that
// send once as a write in flight on the head subject would (bus.ErrSubjectInFlight): the store then
// reads the head key before it sends again (fencedHead), the follow's second read of the key, after
// the one that decides the follow has a registration. The seam answers that read and the ones after
// it "no message", up to misses of them.
func fencedStoreFollow(t *testing.T, misses int64) (*rig, *replica, *contextClient, *atomic.Int64, *atomic.Bool) {
	t.Helper()
	r := newRig(t, rigConfig{})
	text := "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, contextIDOf(t, rigSession, 0), betaTopic)
	refused := &atomic.Bool{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketSending: func(_ context.Context, subject string, batch bool) error {
		if batch && subject == text && refused.CompareAndSwap(false, true) {
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	missed := &atomic.Int64{}
	keySeam(t, a, catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx), nil, func(n int64, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if n < 2 || missed.Load() >= misses {
			return leader()
		}
		missed.Add(1)
		return bus.SubjectMessage{}, bus.ErrNoMessage
	})
	return r, a, c, missed, refused
}

// A fenced store whose read of the head key, which the leader's index lists, answers "no message"
// once reads it again: it finds the head, stores the text once, and the follow commits, counting a
// healed miss.
func TestAFencedStoreWhoseHeadReadMissesOnceReadsItAgainAndStores(t *testing.T) {
	r, a, c, missed, refused := fencedStoreFollow(t, 1)
	healed, persisting := keyMisses(t, a.service)
	textStores := publishesOn(t, r, "$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, betaTopic))
	result, refusal := c.followAs(newChangeID(), betaTopic)
	nowHealed, nowPersisting := keyMisses(t, a.service)
	if !refused.Load() {
		t.Fatal("the replica never refused the fenced store's first send, so the store read no head of its own")
	}
	if missed.Load() != 1 || nowHealed-healed != 1 || nowPersisting != persisting {
		t.Fatalf("the seam answered %d of the fenced store's reads of the head key, counting %d healed and %d persisting misses; want 1, read again and counted healed", missed.Load(), nowHealed-healed, nowPersisting-persisting)
	}
	stored(t, "the follow whose fenced store's head read missed once", result, refusal)
	if n := textStores(); n != 1 {
		t.Errorf("the follow whose fenced store's head read missed once stored beta's text %d times, want once", n)
	}
}

// A fenced store whose read of the head key, which the leader's index lists, answers "no message"
// on both of its reads stores nothing: the follow answers unavailable and commits nothing, counting
// a persisting miss. It charged beta's text and index key to the context's byte budget before the
// store, and gives that charge back once, after its answer.
func TestAFencedStoreWhoseHeadReadAnswersNoMessageStoresNothing(t *testing.T) {
	r, a, c, missed, refused := fencedStoreFollow(t, 2)
	_, persisting := keyMisses(t, a.service)
	refundsEnded := func() {
		testwait.Until(t, "the replica's pending refunds to end", func() (int, bool) {
			n := catchup.PendingContextRefundsForTest(a.service)
			return n, n == 0
		})
	}
	const refundedSeries = `envoy_catchup_budget_faults_total{kind="refunded"}`
	refundsEnded()
	refunded := counter(t, a.service, refundedSeries)
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal := c.followAs(newChangeID(), betaTopic)
	contextRefusedAs(t, "the follow whose fenced store's head read missed twice", native.ContextRefusalUnavailable, result, refusal)
	if !refused.Load() {
		t.Fatal("the replica never refused the fenced store's first send, so the store read no head of its own")
	}
	if _, now := keyMisses(t, a.service); missed.Load() != 2 || now-persisting != 1 {
		t.Errorf("the seam answered %d of the fenced store's reads of the head key, counting %d persisting misses; want 2, counting 1", missed.Load(), now-persisting)
	}
	if msg, held := collectionKey(t, r, collectionTopic(t, c.ctx, betaTopic)); held {
		t.Fatalf("the fenced store whose head read answered no message twice stored the text: %+v", msg)
	}
	refundsEnded()
	if n := counter(t, a.service, refundedSeries) - refunded; n != 1 {
		t.Errorf("the follow whose fenced store's head read missed twice gave back %d charges, want its one charge", n)
	}
	if got := headRevision(t, r, c); got != revision {
		t.Errorf("the follow whose fenced store's head read missed twice moved the head from %d to %d", revision, got)
	}
	onlyLandingSyncs(t, r, "the follow whose fenced store's head read missed twice", before, "$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c))
}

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
			seq := r.writer.OwnerRetirementRequest(0, encode(t, request))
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

// An unconfirmed registration whose landing reads no record of its own is confirmed at the
// resolver's pair: a registration committed before its replica was lost, every read of whose head
// subject's records answers no message, is confirmed by its owner's retirement, a reader that does
// not classify, at its own record and not at the sync its landing wait put, before it is retired.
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
	u.testOwnerRetirement(cut)
	h := testwait.Until(t, "the owner's retirement of the unconfirmed registration", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(u.sid, u.ctx)
		return h, h.Value != nil && h.Value.Status == listenerwire.CatchupStatusRetired
	})
	if missed.Load() == 0 {
		t.Fatal("no read of the unconfirmed registration's records answered no message")
	}
	stream := r.writer.RegistrationStream()
	if h.Value.Registration.ContextRetirementPair == nil {
		t.Fatalf("the owner's retirement left the registration unconfirmed: %+v", h)
	}
	if got := h.Value.Registration.Seq; got != cut || h.Value.Registration.Stream != stream {
		t.Fatalf("the owner's retirement confirmed the registration at %d of %s, want its own record at %d of %s", got, h.Value.Registration.Stream, cut, stream)
	}
	if w := h.Value.Registration.Witness; w == nil || w.Seq != cut || w.Stream != stream {
		t.Fatalf("the owner's retirement confirmed the witness %+v, want the registration's own record at %d of %s", w, cut, stream)
	}
}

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

// The retirement's record really leaves ENVOY_NOTIFICATIONS, so each read of its head subject
// answers "no message" and the subject index, read after the miss, lists no subject. The source has
// passed the head, so while the head key is less than 72 hours old that shows a store fault: a pass
// counts it, leaves the context, and a later pass over the same head counts it no more. From 72 hours
// on the empty subject is proved. The registration's records left by age, while a sync's record between
// them and the retirement is still held, so the pass dates the retirement by the source's next record:
// the head stays while that record is 72 hours old or less and goes once it is older, and with it the
// replica's memory of the fault. Each pass's clock is held at a moment set from a stored time, so no
// step depends on how long the rig takes.
func TestARetirementWhoseRecordAnswersNoMessageIsDatedByTheNextRecordOfItsSource(t *testing.T) {
	const otherSession = "ses_absence_other"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	clock := &passClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c := r.contextOf(1, rigSession, 0)
	confirmedRegistration(t, a, c)
	before := r.streamInfo(bus.Stream).State.LastSeq
	syncNow(t, r)
	awaitSourcedSync(t, r)
	c.retired()
	retirement := landedHead(t, r, c)
	landed := r.writer.Landed(c.sid, c.ctx, retirement.Revision)
	subject := c.contextSubject()
	ageOutThrough(t, r, before)
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(subject)); err != nil {
		t.Fatal(err)
	}
	if held := r.writer.Records(c.sid, c.ctx); len(held) != 0 {
		t.Fatalf("the purge of %s left %d records", subject, len(held))
	}
	// The head subject no longer shows the retirement landed, so a context of another session,
	// whose admission count reads none of rigSession's heads, gives the source progress past the
	// retirement's revision that proves it. The source's next record is that context's first, or a sync
	// that a slow landing wrote before it.
	other := r.contextOf(1, otherSession, 0)
	other.registered(betaTopic)
	next, err := (&bus.Client{Conn: r.operator}).NextBySubject(testnats.Context(t), bus.Stream, native.ContextPrefix+">", landed+1)
	if err != nil {
		t.Fatal(err)
	}
	headKey, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	written := collectionPresent(t, r, headKey)
	if written.Sequence != retirement.Revision {
		t.Fatalf("the head key's last write is %d, want the retirement at %d", written.Sequence, retirement.Revision)
	}
	var reads atomic.Int64
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0 {
			reads.Add(1)
		}
		return leader()
	})
	collector := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{})
	// Just past the refresh age, the youngest age at which a pass's scan meets the context's keys.
	young := written.Time.Add(48*time.Hour + time.Second)
	clock.held.Store(&young)
	if n := counter(t, a.service, catchup.RetirementRecordFaultsSeries); n != 0 {
		t.Fatalf("the replica counted %d store faults before its first pass", n)
	}
	faultCounted := func(what string) {
		t.Helper()
		if n := counter(t, a.service, catchup.RetirementRecordFaultsSeries); n != 1 {
			t.Errorf("%s left the count of store faults at %d, want 1", what, n)
		}
	}
	for _, what := range []string{"the first pass over the young head whose record is gone", "the second pass over it"} {
		if err := collector.Pass(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		faultCounted(what)
	}
	if reads.Load() == 0 {
		t.Fatal("the pass read none of the retired context's head subject")
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != retirement.Revision {
		t.Fatalf("the pass over the retirement whose head key is 72 hours old or less wrote its head: %+v, want the retirement at %d", h, retirement.Revision)
	}
	// Halfway between the two stored times, past 72 hours: the head key's write is more than 72 hours
	// old, the source's next record less.
	between := written.Time.Add(72*time.Hour + next.Time.Sub(written.Time)/2)
	if !next.Time.After(written.Time) {
		t.Fatalf("the source's next record is stored at %v, want it after the head key's write at %v", next.Time, written.Time)
	}
	clock.held.Store(&between)
	collectionPass(t, collector)
	leftWhole(t, r, c, retirement, "the pass over a retirement whose source's next record is 72 hours old or less")
	faultCounted("the pass that finds an earlier record of the source held")
	if n := catchup.CountedFaultsKeptForTest(a.service); n != 1 {
		t.Errorf("the replica keeps %d counted faults while the head stays, want 1", n)
	}
	authority, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := collectionTopic(t, c.ctx, alphaTopic)
	collectionPresent(t, r, authority)
	collectionPresent(t, r, text)
	old := next.Time.Add(72*time.Hour + time.Second)
	clock.held.Store(&old)
	collectionPass(t, collector)
	collectionDeleted(t, r, authority, "72h")
	collectionDeleted(t, r, text, "72h")
	headMarked(t, r, c.ctx)
	faultCounted("the pass that collects the head")
	if n := catchup.CountedFaultsKeptForTest(a.service); n != 0 {
		t.Errorf("the replica keeps %d counted faults once their head is gone, want none", n)
	}
}

// A retirement whose head key's own last write is more than 72 hours old, while its record, which
// the source stored after that write, is younger. The record's block answers every read that loads
// it with "no message", as a load error does, though the stream holds it. That miss proves no
// absence, so nothing dates the retirement: the pass writes nothing and leaves the head and its keys
// for a later pass.
func TestAYoungRetirementWhoseRecordReadAnswersNoMessageKeepsItsHead(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &passClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	c, retirement := collectableRetirement(t, r)
	subject := c.contextSubject()
	own := recordsOf(t, r, c, retirement.Value.Change.ID)[0]
	var before uint64
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Seq < own {
			before = record.Seq
		}
	}
	headKey, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	written := collectionPresent(t, r, headKey)
	record, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, own)
	if err != nil {
		t.Fatal(err)
	}
	if written.Sequence != retirement.Revision || !record.Time.After(written.Time) {
		t.Fatalf("the head key's last write is %d at %v and the retirement's record is at %v; want the retirement at %d, written before its record", written.Sequence, written.Time, record.Time, retirement.Revision)
	}
	// Halfway between the two stored times, past 72 hours: the head key's write is more than 72 hours
	// old, the retirement's record less.
	at := written.Time.Add(72*time.Hour + record.Time.Sub(written.Time)/2)
	clock.held.Store(&at)
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	missed, _ := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && (read.Seq == 0 || read.Seq > before && read.Seq <= own)
	})
	err = attempt.Collect(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass, which answered %v, read none of the retirement's record at %d", err, own)
	}
	leftWhole(t, r, c, retirement, "the pass over a young retirement whose record read answered no message")
	if err == nil {
		t.Fatal("the pass over a young retirement whose record read answered no message answered no error")
	}
}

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
	attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	err := attempt.Collect(testnats.Context(t))
	if missed.Load() == 0 {
		t.Fatalf("the pass read none of the head subject past the follow's record at %d: %v", followed, err)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
}

// A head delete whose read of a key stored after the scan answers "no message" keeps the head. With
// the key still listed by the leader's index, the read goes again once, and "no message" again
// leaves the context to the next pass with a persisting miss counted, the key in place. With the key
// gone from the index at that read, the key still counts as holding a value, since nothing proves it
// absent, and the pass keeps the head with no error, counting nothing.
func TestAHeadDeleteWhoseKeyReadAnswersNoMessageKeepsTheHead(t *testing.T) {
	for _, unlisted := range []bool{false, true} {
		name := "listed"
		if unlisted {
			name = "unlisted"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered("notifications.test.absence.retired")
			c.retired()
			clock.advance(73 * time.Hour)
			attempt := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
			if err := attempt.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			collected := r.writer.Head(c.sid, c.ctx)
			if collected.Value == nil || collected.Value.Collect == nil {
				t.Fatalf("the collection left the head %+v, want its collection record", collected)
			}
			r.writer.Landed(c.sid, c.ctx, collected.Revision)
			key := orphanText(t, r, c.ctx, "notifications.test.absence.stored.after.the.scan")
			subject := "$KV." + native.ContextRecordsBucket + "." + key
			var failed atomic.Pointer[error]
			var missed atomic.Int64
			_, persisting := keyMisses(t, a.service)
			_, restore := keySeam(t, a, catchuptest.ContextRecordsStream, subject, nil, func(n int64, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if unlisted && n > 1 {
					return leader()
				}
				missed.Add(1)
				if unlisted {
					if err := purgeKey(testwait.Context(t), r, catchuptest.ContextRecordsStream, subject); err != nil {
						failed.Store(&err)
						return bus.SubjectMessage{}, err
					}
				}
				return bus.SubjectMessage{}, bus.ErrNoMessage
			})
			err := attempt.DeleteHeads(testnats.Context(t))
			restore()
			if removeErr := failed.Load(); removeErr != nil {
				t.Fatalf("take the key out of the index: %v", *removeErr)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != collected.Revision {
				t.Fatalf("the head delete whose read of a held key answered no message left the head %+v, want the collection record at %d", h, collected.Revision)
			}
			_, nowPersisting := keyMisses(t, a.service)
			if unlisted {
				if err != nil || missed.Load() != 1 || nowPersisting != persisting {
					t.Errorf("the head delete whose key left the index at its read answered %v after %d reads, counting %d persisting misses; want the head kept with no error, counting none", err, missed.Load(), nowPersisting-persisting)
				}
				return
			}
			if !catchup.ReadMissPersistingForTest(err) || missed.Load() != 2 || nowPersisting-persisting != 1 {
				t.Errorf("the head delete whose read of a listed key missed twice answered %v after %d reads, counting %d persisting misses; want the persisting miss after two reads, counting 1", err, missed.Load(), nowPersisting-persisting)
			}
			collectionPresent(t, r, key)
		})
	}
}
