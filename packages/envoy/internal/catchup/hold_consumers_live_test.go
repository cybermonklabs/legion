//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRequestsDuringAHoldAnswerContextHeldAndWriteNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	ready, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	var a *replica
	var c *contextClient
	a = r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{CollectionRecordWriting: func(ctx context.Context, subject string) error {
		if !armed.Load() {
			return nil
		}
		if tries.Add(1) == 1 {
			held := a.pinned.Withhold(subject, "")
			go func() {
				select {
				case <-held.Held():
				case <-ctx.Done():
					held.Drop()
					return
				}
				head := r.writer.Head(c.sid, c.ctx)
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, *head.Value, head.Revision))
				timer := time.NewTimer(100 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
					held.Release()
				case <-ctx.Done():
					held.Drop()
				}
			}()
			return nil
		}
		if tries.Load() == 2 {
			close(ready)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		h := a.pinned.Withhold(subject, "")
		go func() {
			select {
			case <-h.Held():
			case <-ctx.Done():
				h.Drop()
				return
			}
			timer := time.NewTimer(100 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				h.Release()
			case <-ctx.Done():
				h.Drop()
			}
		}()
		return nil
	}}})
	r.cover(a)
	b := r.start("b", 2, replicaConfig{now: clock.now})
	r.standDown(b)
	c = r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held collection re-run", ready)
	awaitContextHeld(t, r, c)
	reader := r.client(1, c.ctx)
	beforeA := len(a.pinnedSubjects(t))
	var answers int64
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for range 20 {
		<-tick.C
		_, refusal := c.followAs(newChangeID(), betaTopic)
		holdRefusal(t, refusal, catchup.ContextHoldRenewEvery)
		answers++
		read := reader.storedRead(readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 1))
		if read.Refusal == nil || read.Refusal.RetryAfterMs == nil || *read.Refusal.RetryAfterMs != 10000 {
			t.Fatalf("held stored read = %+v", read)
		}
		answers++
		tail := c.tailCheck()
		if tail.Refusal == nil || tail.Refusal.RetryAfterMs == nil || *tail.Refusal.RetryAfterMs != 10000 {
			t.Fatalf("held tail = %+v", tail)
		}
		answers++
	}
	for _, subject := range a.pinnedSubjects(t)[beforeA:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("held request wrote %s", subject)
		}
	}
	count := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`)
	for _, other := range r.replicas.all {
		if other != a {
			count += counter(t, other.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`)
		}
	}
	if count != answers {
		t.Errorf("held answers counted %d, client received %d", count, answers)
	}
	let()
	if err := testwait.Receive(t, "the same pass to collect the old text", done); err != nil {
		t.Fatal(err)
	}
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}

func TestTheRecordLandsWithinTheAttemptOverAConfirmationAndAWitnessRecord(t *testing.T) {
	for _, kind := range []string{"confirmation", "witness"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			var armed atomic.Bool
			var tried atomic.Bool
			var c *contextClient
			var pair native.ContextRetirementPair
			confirmed := func() {
				h := r.writer.Head(c.sid, c.ctx)
				value := *h.Value
				contextstate.NameRevisions(&value, h.Revision)
				value.Registration.ContextRetirementPair = &pair
				value.Registration.Witness = &listenerwire.CatchupHeadWitness{
					Identity:              value.Registration.Identity,
					ContextRetirementPair: pair,
				}
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
			}
			witnessed := func() {
				h := r.writer.Head(c.sid, c.ctx)
				value := *h.Value
				contextstate.NameRevisions(&value, h.Revision)
				value.Registration.Witness = &listenerwire.CatchupHeadWitness{
					Identity:              value.Registration.Identity,
					ContextRetirementPair: *value.Registration.ContextRetirementPair,
				}
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
			}
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
				if !armed.Load() || !tried.CompareAndSwap(false, true) {
					return nil
				}
				if kind == "confirmation" {
					confirmed()
				} else {
					witnessed()
				}
				return nil
			}}})
			r.start("b", 2, replicaConfig{now: clock.now})
			c = r.contextOf(1, rigSession, 0)
			registration := c.registered()
			pair = native.ContextRetirementPair{Seq: registration.Commit.RegistrationSeq, Stream: registration.Commit.RegistrationStream}
			c.followed(alphaTopic)
			c.unfollowed(alphaTopic)
			if kind == "witness" {
				confirmed()
				r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
					RecoveryID: "test-written-before-the-witness", PreviousStreamID: r.writer.NotificationsIdentity(),
					StreamID: "restored-before-the-witness", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
				})
			}
			clock.advance(73 * time.Hour)
			pass := collectionAttempt(t, passCollector(a), c.ctx)
			armed.Store(true)
			before := len(a.pinnedSubjects(t))
			began := time.Now()
			if err := pass.Collect(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if time.Since(began) >= 120*time.Second {
				t.Error("re-run exceeded T_a")
			}
			collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
			confirmedOnAnswer(t, r, c, registration.Commit.Change, pair)
			witnessedOnAnswer(t, r, c, registration.Commit.Change, pair)
			holdsCounted(t, a.service, "landed")
			for _, subject := range a.pinnedSubjects(t)[before:] {
				if subject == native.ContextSyncKeySubject {
					t.Error("held re-run wrote h.sync")
				}
			}
		})
	}
}

func TestAHeldAttemptAcrossANotificationsRestoreDecidesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var c *contextClient
	var written uint64
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if !armed.CompareAndSwap(true, false) {
			return nil
		}
		h := r.writer.Head(c.sid, c.ctx)
		value := *h.Value
		contextstate.NameRevisions(&value, h.Revision)
		pair := *value.Registration.ContextRetirementPair
		value.Registration.Witness = &listenerwire.CatchupHeadWitness{
			Identity:              value.Registration.Identity,
			ContextRetirementPair: pair,
		}
		written = r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
		r.writer.Landed(c.sid, c.ctx, written)
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
			RecoveryID: "test-written-inside-the-attempt", PreviousStreamID: r.writer.NotificationsIdentity(),
			StreamID: "restored-inside-the-attempt", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
		})
		return nil
	}}})
	c = unfollowedContext(r, clock)
	text := collectionTopic(t, c.ctx, alphaTopic)
	before := collectionPresent(t, r, text)
	registration := r.writer.Head(c.sid, c.ctx).Value.Registration
	pair := *registration.ContextRetirementPair
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	if err := pass.Collect(testnats.Context(t)); err == nil {
		t.Error("the held attempt left no context, though ENVOY_NOTIFICATIONS was restored inside it")
	}
	holdsCounted(t, a.service, "failed")
	if after := collectionPresent(t, r, text); after.Sequence != before.Sequence {
		t.Errorf("the held attempt that a restore crossed rewrote the topic text at %d, want its unchanged revision %d", after.Sequence, before.Sequence)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != written {
		t.Fatalf("the held attempt that a restore of ENVOY_NOTIFICATIONS crossed wrote the head %+v, want the confirmation at %d", h, written)
	}
	confirmedOnAnswer(t, r, c, registration.ID, pair)
	witnessedOnAnswer(t, r, c, registration.ID, pair)
	collectionPass(t, passCollector(a))
	collectionDeleted(t, r, text, "72h")
	confirmedOnAnswer(t, r, c, registration.ID, pair)
	witnessedOnAnswer(t, r, c, registration.ID, pair)
}

func TestAHoldEndsTimedOut(t *testing.T) {
	holdEnds(t, "timed_out")
}

func TestAHoldEndsConnectionEnded(t *testing.T) {
	holdEnds(t, "connection_ended")
}

func holdEnds(t *testing.T, outcome string) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var attempts atomic.Int64
	var a *replica
	a = r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(ctx context.Context, _ string) error {
		if !armed.Load() {
			return nil
		}
		if attempts.Add(1) == 1 {
			return bus.ErrSubjectInFlight
		}
		if outcome == "connection_ended" {
			catchup.PinnedClientForTest(a.service).Close()
			return bus.ErrConnectionEnded
		}
		<-ctx.Done()
		return context.Cause(ctx)
	}}})
	b := r.start("b", 2, replicaConfig{now: clock.now, configure: heldTimes.configure})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	began := time.Now()
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	err := testwait.Receive(t, "the held attempt to end", done)
	if outcome == "timed_out" && (!errors.Is(err, context.DeadlineExceeded) || time.Since(began) < heldTimes.attempt) {
		t.Fatalf("timed out after %s with %v, want T_a %s", time.Since(began), err, heldTimes.attempt)
	}
	if outcome == "connection_ended" && err == nil {
		t.Fatal("ended connection completed its attempt")
	}
	holdsCounted(t, a.service, outcome)
	if count := counter(t, a.service, `envoy_catchup_context_hold_seconds_bucket{le="150"}`); count != 1 {
		t.Errorf("150-second bucket = %d", count)
	}
	if attempts.Load() < 2 {
		t.Fatal("the held attempt never reached its withheld record")
	}
	armed.Store(false)
	collectionPass(t, passCollector(b))
	collectionDeleted(t, r, collectionTopic(t, c.ctx, alphaTopic), "72h")
}
