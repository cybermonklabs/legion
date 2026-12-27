//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type tries struct {
	armed   atomic.Bool
	subject atomic.Pointer[string]
	n       atomic.Int64
}

func (c *tries) writing(_ context.Context, subject string) {
	if want := c.subject.Load(); c.armed.Load() && want != nil && *want == subject {
		c.n.Add(1)
	}
}

func (c *tries) watch(subject string) { c.subject.Store(&subject) }

func (c *tries) atLeast(t *testing.T, what string, n int64) {
	t.Helper()
	testwait.Until(t, what, func() (int64, bool) {
		got := c.n.Load()
		return got, got >= n
	})
}

func TestACommittedRegistrationIsConfirmedOnceRoomFrees(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	c := r.contextOf(1, rigSession, 0)
	headSubject := catchuptest.HeadKey(t, c.sid, c.ctx)
	confirming, release := make(chan struct{}, 1), make(chan struct{})
	var once atomic.Bool
	var sends atomic.Int64
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		if subject != headSubject {
			return
		}
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil || h.Value.Registration.ContextRetirementPair != nil {
			return
		}
		sends.Add(1)
		if once.CompareAndSwap(false, true) {
			confirming <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}}})
	request := c.registerRequest()
	request = acknowledging(request, challenged(t, "the registration", c.registerWith(request)).Challenge)
	done := collectionAsync(c, listenerwire.CatchupVerbRegister, encode(t, request))
	testwait.Receive(t, "the committed registration before its confirmation", confirming)
	free := fillContextRecords(t, r)
	close(release)
	attempts := testwait.Until(t, "the confirmation to be sent again or the committing request to answer", func() (int64, bool) {
		n := sends.Load()
		return n, n >= 2 || len(done) > 0
	})
	var answer collectionResponse
	answeredWhileFull := false
	select {
	case answer = <-done:
		answeredWhileFull = true
	default:
	}
	free()
	if !answeredWhileFull {
		answer = testwait.Receive(t, "the committing request's answer", done)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Witness == nil {
		t.Errorf("the registration left an unconfirmed head after room freed: %+v; answer %s (%v)", h, answer.body, answer.err)
	}
	if attempts < 2 {
		t.Errorf("the confirmation was sent %d times before room freed, want at least two without a client retry", attempts)
	}
	if answeredWhileFull {
		t.Errorf("the registration answered %s (%v) before its confirmation had room", answer.body, answer.err)
	}
	if answer.err != nil {
		t.Error(answer.err)
	} else if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](answer.body); err != nil {
		t.Errorf("the registration answered %s: %v", answer.body, err)
	}
	if n := commitsOf(r, c, request.Change); n != 1 {
		t.Errorf("the registration left %d commits, want one", n)
	}
}

func TestASettlingWriteAtAFullStoreIsStoredOnce(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	subject := catchuptest.HeadKey(t, c.sid, c.ctx)
	before := r.writer.Head(c.sid, c.ctx)
	var attempts, refusals, stores atomic.Int64
	t.Cleanup(catchup.PinnedClientForTest(a.service).AnswerStoresForTest(func(write bus.StoredWrite, stream func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := stream()
		if write.Stream == catchuptest.ContextRecordsStream && write.Subject == subject {
			n := attempts.Add(1)
			if errors.Is(err, bus.ErrBucketFull) {
				refusals.Add(1)
			}
			if err == nil {
				stores.Add(1)
			}
			t.Logf("owner retirement head-write attempt=%d stream=%s subject=%s headers=%v acknowledgement=%+v error=%v", n, write.Stream, write.Subject, write.Header, ack, err)
			var refusal *jetstream.APIError
			if errors.As(err, &refusal) {
				t.Logf("owner retirement server refusal: api_code=%d description=%q", refusal.ErrorCode, refusal.Description)
			}
		}
		return ack, err
	}))
	free := fillContextRecords(t, r)
	acks := recordOwnerAcks(t, r)
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: before.Revision}
	change := catchup.OwnerRetirementChange(request)
	seq := r.writer.OwnerRetirementRequest(0, encode(t, request))
	sent := testwait.Until(t, "the retirement's second head-write attempt or its request's terminal acknowledgement", func() (int64, bool) {
		acked := len(acks.of(seq, "+ACK")) > 0
		n := attempts.Load()
		return n, n >= 2 || acked
	})
	terminal := acks.of(seq, "+ACK")
	earlyTerminal := len(terminal) > 0
	t.Logf("owner retirement before freeing room: request_sequence=%d request_revision=%d change=%s attempts=%d full_refusals=%d terminal_acks=%+v", seq, request.Revision, change, sent, refusals.Load(), terminal)
	if sent < 2 {
		t.Errorf("the retirement's commit was sent %d times before room freed, want at least two without a client retry", sent)
	}
	if refusals.Load() == 0 {
		t.Error("the owner retirement's head write received no actual full-bucket refusal")
	}
	if len(terminal) > 0 {
		t.Errorf("the owner retirement request at %d was terminally acknowledged while the bucket was full: %+v", seq, terminal)
	}
	if got := r.writer.Head(c.sid, c.ctx); got.Revision != before.Revision {
		t.Fatalf("the refused retirement moved the head to %+v", got)
	}
	free()
	h := r.writer.Head(c.sid, c.ctx)
	if len(terminal) == 0 {
		h = testwait.Until(t, "the retirement to be stored once room frees", func() (catchuptest.StoredHead, bool) {
			h := r.writer.Head(c.sid, c.ctx)
			return h, h.Value != nil && h.Value.Retirement != nil && h.Value.Change.ID == change
		})
		r.writer.Landed(c.sid, c.ctx, h.Revision)
		terminal = []ownerAck{acks.acknowledged(t, "the stored retirement request to be acknowledged", seq)}
	}
	if h.Value == nil || h.Value.Change.ID != change || h.Value.Retirement == nil ||
		h.Value.Retirement.Term != request.Term || h.Value.Retirement.Revision != request.Revision {
		t.Errorf("the owner retirement request at %d left no matching retirement commit for change %s: head revision=%d value=%+v", seq, change, h.Revision, h.Value)
	}
	if n := stores.Load(); n != 1 {
		t.Errorf("the owner retirement stored %d head commits, want one", n)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		t.Logf("owner retirement sourced record: sequence=%d revision=%d value=%+v", record.Seq, record.Revision, record.Value)
		if record.Value != nil {
			t.Logf("owner retirement sourced value: %s", encode(t, *record.Value))
		}
	}
	n := commitsOf(r, c, change)
	t.Logf("owner retirement final state: request_sequence=%d request_revision=%d change=%s attempts=%d full_refusals=%d early_terminal_ack=%t terminal_acks=%+v head_revision=%d head=%+v stored_commits=%d sourced_commits=%d", seq, request.Revision, change, attempts.Load(), refusals.Load(), earlyTerminal, terminal, h.Revision, h.Value, stores.Load(), n)
	if h.Value != nil {
		t.Logf("owner retirement final head: %s", encode(t, *h.Value))
	}
	if n != 1 {
		t.Errorf("the retirement left %d commits, want one", n)
	}
}

func TestCollectionSettlesItsRecordAndHeadDeleteAtAFullBucket(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	clock := &collectionClock{}
	sent := &tries{}
	var refuseDelete atomic.Bool
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketSending: func(ctx context.Context, subject string, _ bool) error {
		sent.writing(ctx, subject)
		if want := sent.subject.Load(); refuseDelete.Load() && want != nil && *want == subject {
			return bus.ErrBucketFull
		}
		return nil
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	clock.advance(73 * time.Hour)
	p := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx)
	sent.watch(catchuptest.HeadKey(t, c.sid, c.ctx))
	free := fillContextRecords(t, r)
	sent.armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- p.Collect(testnats.Context(t)) }()
	sent.atLeast(t, "the collection record to be sent again at the full bucket", 2)
	free()
	if err := testwait.Receive(t, "the collection attempt's end", done); err != nil {
		t.Fatal(err)
	}
	recorded := r.writer.Head(c.sid, c.ctx)
	if recorded.Value == nil || recorded.Value.Collect == nil {
		t.Fatalf("the collection attempt stored no collection record: %+v", recorded)
	}
	r.writer.Landed(c.sid, c.ctx, recorded.Revision)
	// A full bucket refuses the head's marker here alone, so the slot entry's removal lands and the
	// case reaches the head delete whatever the server does with a marker at its byte limit.
	sent.n.Store(0)
	refuseDelete.Store(true)
	go func() { done <- p.DeleteHeads(testnats.Context(t)) }()
	select {
	case err := <-done:
		if !errors.Is(err, bus.ErrBucketFull) {
			t.Fatalf("the fifth step at the full bucket answered %v, want its refused head delete", err)
		}
	case <-time.After(fullBucketLandingWait):
		t.Fatalf("the fifth step still waited at the full bucket after %s", fullBucketLandingWait)
	}
	if n := sent.n.Load(); n != 1 {
		t.Errorf("the pass sent the refused head delete %d times, want once", n)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != recorded.Revision {
		t.Fatalf("the refused head delete moved the head from %d to %+v", recorded.Revision, h)
	}
	refuseDelete.Store(false)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	key, _ := native.ContextHeadKey(c.sid, c.ctx)
	collectionDeleted(t, r, key, "72h")
	collects := 0
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Collect != nil {
			collects++
		}
	}
	if collects != 1 {
		t.Errorf("the pass stored %d collection records, want one", collects)
	}
}

// The fallback sync's wait at a full bucket reads no head, but the pass collects the head the sync
// proves by its kind's rule, a creation head by its own revision's age and a retired head by its
// retirement's dating, so the case runs on a head of each kind.
func TestTheFallbackSyncWaitsAtAFullBucketAndLandsOnceRoomFrees(t *testing.T) {
	for _, creation := range []bool{true, false} {
		t.Run(fmt.Sprintf("creation_%t", creation), func(t *testing.T) {
			r := newRig(t, rigConfig{store: limitedContextRecords})
			clock := &collectionClock{}
			sent := &tries{}
			sent.watch(native.ContextSyncKeySubject)
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWriting: sent.writing}})
			var cid string
			if creation {
				cid, _ = abandonedCreation(t, r, 0)
				r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
			} else {
				c := r.contextOf(1, rigSession, 0)
				c.registered()
				c.retired()
				cid = c.ctx
			}
			dropContextRecords(t, r)
			clock.advance(73 * time.Hour)
			p, err := catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).ScanContext(testnats.Context(t), rigSession, cid)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Prove(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			free := fillContextRecords(t, r)
			sent.armed.Store(true)
			done := make(chan error, 1)
			go func() { done <- p.Fallback(testnats.Context(t)) }()
			sent.atLeast(t, "the fallback sync to be sent again at the full bucket", 2)
			free()
			if err := testwait.Receive(t, "the pass's fallback", done); err != nil {
				t.Fatal(err)
			}
			synced := collectionPresent(t, r, native.ContextSyncKey)
			if err := p.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if err := p.DeleteHeads(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if got := collectionPresent(t, r, native.ContextSyncKey); got.Sequence != synced.Sequence {
				t.Errorf("the pass stored h.sync at %d and again at %d", synced.Sequence, got.Sequence)
			}
			key, _ := native.ContextHeadKey(rigSession, cid)
			collectionDeleted(t, r, key, "72h")
		})
	}
}

func TestAFullNotificationsStreamHoldsTheHeadAndTheRetryFindsTheCommit(t *testing.T) {
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxBytes, store.Stream.Discard = 256<<10, natsgo.DiscardNew
		}
	}})
	r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	r.fillNotifications()
	change := newChangeID()
	result, refusal := c.followAs(change, betaTopic)
	contextRefusedAs(t, "the follow whose record cannot land", native.ContextRefusalUnavailable, result, refusal)
	committed := r.writer.Head(c.sid, c.ctx)
	if committed.Value == nil || committed.Value.Change.ID != change {
		t.Fatalf("the follow left the head %+v, want its commit stored", committed)
	}
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(bustest.FillSubject+".>")); err != nil {
		t.Fatal(err)
	}
	r.writer.Landed(c.sid, c.ctx, committed.Revision)
	result, refusal = c.followAs(change, betaTopic)
	stored(t, "the follow's retry", result, refusal)
	if n := commitsOf(r, c, change); n != 1 {
		t.Errorf("the follow and its retry left %d commits, want one", n)
	}
}

func TestAFullStoreSettlingRetryReadsAndResolvesAgain(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirm=%t", confirm), func(t *testing.T) {
			r := newRig(t, rigConfig{store: limitedContextRecords})
			mode := "24d"
			if confirm {
				mode = "24d second run"
			}
			state := testWrittenResolution(t, r, mode)
			c := state.c
			sent := &tries{}
			sent.watch(catchuptest.HeadKey(t, c.sid, c.ctx))
			sent.armed.Store(true)
			a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: sent.writing}})
			free := fillContextRecords(t, r)
			done := make(chan error, 1)
			go func() {
				_, err := catchup.SettleHeadAtForTest(testnats.Context(t), a.service, c.sid, c.ctx, native.ContextRetirementPair{Seq: 35, Stream: resolutionStream(t, "archive")}, confirm)
				done <- err
			}()
			attempts := testwait.Until(t, "the settling write to be sent again or to finish at the full bucket", func() (int64, bool) {
				n := sent.n.Load()
				return n, n >= 2 || len(done) > 0
			})
			free()
			err := testwait.Receive(t, "the settling write's end", done)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil {
				t.Fatalf("the settling write left no head value: %+v; result %v", h, err)
			}
			witness := h.Value.Registration.Witness
			if witness == nil || witness.Seq != 40 || witness.Stream != r.writer.RegistrationStream() {
				t.Errorf("the settling write stored the witness %+v, want the pair it resolved again, 40", witness)
			}
			if pair := h.Value.Registration.ContextRetirementPair; confirm && (pair == nil || pair.Seq != 40) {
				t.Errorf("the confirmation stored the pair %+v, want the pair it resolved again, 40", pair)
			}
			if attempts < 2 {
				t.Errorf("the settling write was sent %d times before room freed, want at least two", attempts)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
}
