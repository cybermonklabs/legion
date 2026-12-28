package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type rowReads struct {
	natsgo.KeyValue
	inner  bus.KeyValue
	mu     sync.Mutex
	key    string
	before func(ctx context.Context)
	fail   error
	after  func()
	stale  map[string]natsgo.KeyValueEntry
	leader atomic.Int32
	copied atomic.Int32
}

func (r *rowReads) wrap(kv bus.KeyValue) bus.KeyValue {
	r.KeyValue = kv.Legacy()
	r.inner = kv
	return bus.NewKeyValue(r, kv.WatchHandle(), kv.Streams())
}

func (r *rowReads) arm(key string, before func(ctx context.Context), fail error, after func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.before, r.fail, r.after = key, before, fail, after
}

func (r *rowReads) answerStale(t *testing.T, key string) {
	t.Helper()
	entry, err := r.KeyValue.Get(key)
	if err != nil {
		t.Fatalf("setup: read %s's row: %v", key, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stale == nil {
		r.stale = map[string]natsgo.KeyValueEntry{}
	}
	r.stale[key] = entry
}

func (r *rowReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	armed := r.key != "" && key == r.key
	before, fail, after := r.before, r.fail, r.after
	if armed {
		r.key = ""
	}
	r.mu.Unlock()
	if !armed {
		return r.inner.NewestFromLeader(ctx, key)
	}
	r.leader.Add(1)
	if before != nil {
		before(ctx)
	}
	if fail != nil {
		return nil, fail
	}
	entry, err := r.inner.NewestFromLeader(ctx, key)
	if after != nil {
		after()
	}
	return entry, err
}

func (r *rowReads) Get(key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	stale, ok := r.stale[key]
	r.mu.Unlock()
	if ok {
		r.copied.Add(1)
		return stale, nil
	}
	return r.KeyValue.Get(key)
}

type reconcileRig struct {
	c     *causeCase
	reads *rowReads
}

func newReconcileRig(t *testing.T, interests, known *bucketWriteProbe) *reconcileRig {
	t.Helper()
	reads := &rowReads{}
	wrap := reads.wrap
	if interests != nil {
		wrap = func(kv bus.KeyValue) bus.KeyValue { return reads.wrap(interests.wrap(kv)) }
	}
	cfg := causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(wrap)}}
	if known != nil {
		cfg.knownOptions = []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(known.wrap)}
	}
	return &reconcileRig{c: newCauseCase(t, cfg), reads: reads}
}

func (r *reconcileRig) holdRecordWrite(t *testing.T, target string, afterRelease func()) (reached, release chan struct{}) {
	t.Helper()
	reached, release = make(chan struct{}), make(chan struct{})
	life := testwait.Context(t)
	var once atomic.Bool
	r.c.a.known.SetRegistrationWriteFault(func(_ context.Context, sessionID string, _ []byte) error {
		if sessionID != target || !once.CompareAndSwap(false, true) {
			return nil
		}
		close(reached)
		select {
		case <-release:
		case <-life.Done():
			return life.Err()
		}
		if afterRelease != nil {
			afterRelease()
		}
		return nil
	})
	t.Cleanup(func() { r.c.a.known.SetRegistrationWriteFault(nil) })
	return reached, release
}

func (r *reconcileRig) register(t *testing.T, s *causeSession, topics ...string) chan *httptest.ResponseRecorder {
	t.Helper()
	body := maps.Clone(s.body)
	body["topics"] = slices.Clone(topics)
	encoded := s.encoded(t, body)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- r.c.a.send(http.MethodPost, "/v1/interests/subscribe", encoded, nil) }()
	return answer
}

func (r *reconcileRig) registerOK(t *testing.T, s *causeSession, topics ...string) {
	t.Helper()
	if got := testwait.Receive(t, "the registration's answer", r.register(t, s, topics...)); got.Code != http.StatusOK {
		t.Fatalf("setup: the registration of %v answered %d %s", topics, got.Code, got.Body.String())
	}
}

func (r *reconcileRig) unsubscribe(t *testing.T, s *causeSession, topics ...string) chan int {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": s.id, "topics": topics})
	if err != nil {
		t.Fatal(err)
	}
	answer := make(chan int, 1)
	go func() { answer <- r.c.a.send(http.MethodPost, "/v1/interests/unsubscribe", string(body), nil).Code }()
	return answer
}

func (r *reconcileRig) adminDelete(t *testing.T, target string) {
	t.Helper()
	if code := r.c.a.send(http.MethodDelete, "/v1/interests/"+target, "", nil).Code; code >= http.StatusMultipleChoices {
		t.Fatalf("setup: the admin delete of %s's interests answered %d", target, code)
	}
}

func (r *reconcileRig) record(t *testing.T, target string) ([]string, bool) {
	t.Helper()
	record, found, err := r.c.a.known.Read(testwait.Context(t), target)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", target, err)
	}
	return record.Topics, found
}

func lostAnswers(key string, armed *atomic.Bool) *bucketWriteProbe {
	probe := &bucketWriteProbe{}
	probe.answer = func(w observedBucketWrite) error {
		if w.key == key && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
			return natsgo.ErrTimeout
		}
		return nil
	}
	return probe
}

func TestARegistrationWhoseRecordAnswerWasLostTakesOffTheTopicsItsRowLost(t *testing.T) {
	t.Parallel()
	const kept, deleted = "notifications.team.lost-answer-kept", "notifications.team.lost-answer-deleted"
	for _, row := range []struct {
		name string
		del  bool
	}{
		{"the session's interests deleted while the write was held", true},
		{"control: no delete", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "lost_answer")
			var lose atomic.Bool
			r := newReconcileRig(t, nil, lostAnswers(s.id, &lose))
			reached, release := r.holdRecordWrite(t, s.id, func() { lose.Store(true) })
			answer := r.register(t, s, kept, deleted)
			testwait.Receive(t, "the registration's record write", reached)
			if row.del {
				r.adminDelete(t, s.id)
			}
			close(release)
			got := testwait.Receive(t, "the registration's answer", answer)
			if lose.Load() {
				t.Fatal("setup: the answer to the record's write was not lost")
			}
			topics, found := r.record(t, s.id)
			if !row.del {
				if got.Code != http.StatusOK || !slices.Contains(topics, deleted) {
					t.Errorf("control: the registration answered %d and the record holds %v (found %t); want 200 and %s", got.Code, topics, found, deleted)
				}
				return
			}
			if got.Code != http.StatusOK && got.Code != http.StatusServiceUnavailable {
				t.Errorf("the registration answered %d %s; want 200 or the retryable 503", got.Code, got.Body.String())
			}
			if slices.Contains(topics, deleted) {
				t.Errorf("after the delete the record holds %v; want no %s, which the record that stands took after its answer was lost", topics, deleted)
			}
		})
	}
}

func TestARegistrationsReconcileKeepsATopicALaterRegistrationAdded(t *testing.T) {
	t.Parallel()
	const kept, deleted, later = "notifications.team.later-kept", "notifications.team.later-deleted", "notifications.team.later-added"
	for _, row := range []struct {
		name  string
		later bool
	}{
		{"another listener registers the session after the reconcile read the row", true},
		{"control: no later registration", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReconcileRig(t, nil, nil)
			s := newCauseSession(t, "later_registration")
			b := r.c.second(t, causeRigConfig{})
			body := maps.Clone(s.body)
			body["topics"] = []string{later}
			encoded := s.encoded(t, body)
			var laterCode atomic.Int32
			registerLater := func() {
				if row.later {
					laterCode.Store(int32(b.send(http.MethodPost, "/v1/interests/subscribe", encoded, nil).Code))
				}
			}
			reached, release := r.holdRecordWrite(t, s.id, func() { r.reads.arm(s.id, nil, nil, registerLater) })
			answer := r.register(t, s, kept, deleted)
			testwait.Receive(t, "the first registration's record write", reached)
			r.adminDelete(t, s.id)
			close(release)
			got := testwait.Receive(t, "the first registration's answer", answer)
			topics, _ := r.record(t, s.id)
			if slices.Contains(topics, deleted) {
				t.Errorf("after the delete the record holds %v; want no %s", topics, deleted)
			}
			if !row.later {
				if got.Code != http.StatusOK {
					t.Errorf("control: the first registration answered %d %s; want 200", got.Code, got.Body.String())
				}
				return
			}
			if laterCode.Load() != http.StatusOK {
				t.Fatalf("the later registration answered %d; want 200", laterCode.Load())
			}
			if !slices.Contains(topics, later) {
				t.Errorf("the record holds %v; want %s, which the later registration put on the row and the record after the first registration's reconcile read the row", topics, later)
			}
		})
	}
}

func TestAResentUnsubscribeWhoseAnswerWasLostFencesARegistrationHeldBehindIt(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.resent-kept", "notifications.team.resent-removed"
	for _, row := range []struct {
		name        string
		unsubscribe bool
	}{
		{"the unsubscribe's answer lost after its row write, and the unsubscribe sent again", true},
		{"control: no unsubscribe", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "resent_unsubscribe")
			s.body["capabilities"] = []string{"steer"}
			var lose atomic.Bool
			r := newReconcileRig(t, lostAnswers(s.id, &lose), nil)
			r.registerOK(t, s, kept)
			reached, release := r.holdRecordWrite(t, s.id, func() {
				if row.unsubscribe {
					r.reads.arm(s.id, nil, errors.New("the reconcile's row read failed"), nil)
				}
			})
			answer := r.register(t, s, kept, removed)
			testwait.Receive(t, "the held registration's record write", reached)
			if row.unsubscribe {
				lose.Store(true)
				if first := testwait.Receive(t, "the unsubscribe's answer", r.unsubscribe(t, s, removed)); first < http.StatusMultipleChoices {
					t.Fatalf("setup: the unsubscribe whose answer was lost answered %d", first)
				}
				if lose.Load() {
					t.Fatal("setup: the answer to the unsubscribe's row write was not lost")
				}
				if code := testwait.Receive(t, "the replayed unsubscribe's answer", r.unsubscribe(t, s, removed)); code != http.StatusOK {
					t.Fatalf("the replayed unsubscribe answered %d", code)
				}
			}
			close(release)
			got := testwait.Receive(t, "the held registration's answer", answer)
			topics, _ := r.record(t, s.id)
			if !row.unsubscribe {
				if got.Code != http.StatusOK || !slices.Contains(topics, removed) {
					t.Errorf("control: the held registration answered %d and the record holds %v; want 200 and %s", got.Code, topics, removed)
				}
				return
			}
			if slices.Contains(topics, removed) {
				t.Errorf("after the unsubscribe of %s the record holds %v (the held registration answered %d); want the held registration fenced by the record write of the unsubscribe sent again", removed, topics, got.Code)
			}
		})
	}
}

func TestARegistrationOverAnUndecodableRecordTakesOffTheTopicsItsRowLost(t *testing.T) {
	t.Parallel()
	const kept, deleted = "notifications.team.undecodable-kept", "notifications.team.undecodable-deleted"
	for _, row := range []struct {
		name string
		del  bool
	}{
		{"the session's interests deleted while the write was held", true},
		{"control: no delete", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReconcileRig(t, nil, nil)
			s := newCauseSession(t, "undecodable_record")
			if _, err := openKnownBucket(t, r.c.url).Put(s.id, []byte("not a known-session record")); err != nil {
				t.Fatalf("setup: store the undecodable record: %v", err)
			}
			reached, release := r.holdRecordWrite(t, s.id, nil)
			answer := r.register(t, s, kept, deleted)
			testwait.Receive(t, "the registration's record write", reached)
			if row.del {
				r.adminDelete(t, s.id)
			}
			close(release)
			got := testwait.Receive(t, "the registration's answer", answer)
			topics, found := r.record(t, s.id)
			if !row.del {
				if got.Code != http.StatusOK || !slices.Contains(topics, deleted) {
					t.Errorf("control: the registration answered %d and the record holds %v (found %t); want 200 and %s", got.Code, topics, found, deleted)
				}
				return
			}
			if got.Code != http.StatusOK && got.Code != http.StatusServiceUnavailable {
				t.Errorf("the registration answered %d %s; want 200 or the retryable 503", got.Code, got.Body.String())
			}
			if slices.Contains(topics, deleted) {
				t.Errorf("after the delete the record holds %v; want no %s", topics, deleted)
			}
		})
	}
}

func TestARegistrationWhoseReconcileCannotJudgeTheRowAnswersTheRetryable503(t *testing.T) {
	t.Parallel()
	const kept = "notifications.team.unjudged-kept"
	for _, row := range []struct {
		name   string
		fail   error
		before func(t *testing.T, url, sessionID string)
	}{
		{name: "the leader refuses the read", fail: fmt.Errorf("read the row: %w", natsgo.ErrPermissionViolation)},
		{name: "the read fails", fail: errors.New("the reconcile's row read failed")},
		{name: "the row is gone", before: func(t *testing.T, url, sessionID string) {
			if err := openInterestBucket(t, url).Delete(sessionID); err != nil {
				t.Errorf("delete the row: %v", err)
			}
		}},
		{name: "the row cannot be decoded", before: func(t *testing.T, url, sessionID string) {
			if _, err := openInterestBucket(t, url).Put(sessionID, []byte("not an interest row")); err != nil {
				t.Errorf("store the undecodable row: %v", err)
			}
		}},
		{name: "control: a row the reconcile reads"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "unjudged_row")
			var r *reconcileRig
			known := &bucketWriteProbe{}
			known.after = func(w observedBucketWrite) {
				if w.key != s.id || w.kind == "Delete" {
					return
				}
				var before func(context.Context)
				if row.before != nil {
					before = func(context.Context) { row.before(t, r.c.url, s.id) }
				}
				r.reads.arm(s.id, before, row.fail, nil)
			}
			r = newReconcileRig(t, nil, known)
			got := testwait.Receive(t, "the registration's answer", r.register(t, s, kept))
			if r.reads.leader.Load() == 0 {
				t.Fatal("the registration completed without a leader row judgment")
			}
			if row.fail == nil && row.before == nil {
				if got.Code != http.StatusOK {
					t.Errorf("control: the registration answered %d %s; want 200", got.Code, got.Body.String())
				}
				return
			}
			if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "1" {
				t.Errorf("the registration answered %d with Retry-After %q: %s; want the retryable 503 with Retry-After 1, since its reconcile could not judge the row", got.Code, got.Header().Get("Retry-After"), got.Body.String())
			}
		})
	}
}

func TestARegistrationReconcilesWithinItsFinalBound(t *testing.T) {
	t.Parallel()
	const kept, budget = "notifications.team.final-kept", time.Second
	s := newCauseSession(t, "final_bound")
	clk := clocktest.New(time.Now())
	final := clk.Now().Add(budget + knownRecordWriteBound())
	var r *reconcileRig
	var attempts atomic.Int32
	var judged atomic.Bool
	known := &bucketWriteProbe{}
	known.beforeSend = func(kind, key string) error {
		if key != s.id || kind == "Delete" {
			return nil
		}
		switch attempts.Add(1) {
		case 1:
			return natsgo.ErrTimeout
		case 2:
			clk.Set(final.Add(-450 * time.Millisecond))
			r.reads.arm(s.id, func(context.Context) {
				judged.Store(true)
				if !slices.Contains(clk.Armed(), final) {
					t.Errorf("the reconcile has no timer armed at final %v: %v", final, clk.Armed())
				}
			}, nil, nil)
		}
		return nil
	}
	r = newReconcileRig(t, nil, known)
	r.c.a.deps.clock = clk
	r.c.a.deps.registrationBudget = budget
	got := testwait.Receive(t, "the registration's answer", r.register(t, s, kept))
	requireStatus(t, got, http.StatusOK, "the registration with a bounded reconcile")
	if attempts.Load() != 2 || !judged.Load() {
		t.Errorf("record attempts %d, leader row judged %t; want one retry followed by reconciliation", attempts.Load(), judged.Load())
	}
	if clk.Now().After(final) {
		t.Errorf("the answer exceeded final by %v", clk.Now().Sub(final))
	}
}

func TestAReconcileReadsTheRowFromTheBucketsLeader(t *testing.T) {
	t.Parallel()
	const kept, removed, later = "notifications.team.leader-kept", "notifications.team.leader-removed", "notifications.team.leader-later"
	t.Run("a copy that still holds a removed topic", func(t *testing.T) {
		t.Parallel()
		r := newReconcileRig(t, nil, nil)
		s := newCauseSession(t, "copy_holds_removed")
		r.registerOK(t, s, kept, removed)
		r.reads.answerStale(t, s.id)
		if code := testwait.Receive(t, "the unsubscribe's answer", r.unsubscribe(t, s, removed)); code != http.StatusOK {
			t.Fatalf("setup: the unsubscribe answered %d", code)
		}
		if topics, _ := r.record(t, s.id); slices.Contains(topics, removed) {
			t.Errorf("after the unsubscribe of %s the record holds %v (the copy answered %d reads); want it taken off, as the row the leader holds lacks it", removed, topics, r.reads.copied.Load())
		}
	})
	t.Run("a copy that lacks a later registration's topic", func(t *testing.T) {
		t.Parallel()
		r := newReconcileRig(t, nil, nil)
		s := newCauseSession(t, "copy_lacks_later")
		r.registerOK(t, s, kept)
		r.reads.answerStale(t, s.id)
		b := r.c.second(t, causeRigConfig{})
		body := maps.Clone(s.body)
		body["topics"] = []string{kept, later}
		if code := b.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, body), nil).Code; code != http.StatusOK {
			t.Fatalf("setup: the later registration answered %d", code)
		}
		if code := testwait.Receive(t, "the unsubscribe's answer", r.unsubscribe(t, s, "notifications.team.leader-never")); code != http.StatusOK {
			t.Fatalf("setup: the unsubscribe answered %d", code)
		}
		if topics, _ := r.record(t, s.id); !slices.Contains(topics, later) {
			t.Errorf("after an unsubscribe of a topic the session never followed the record holds %v (the copy answered %d reads); want %s, which the row the leader holds names", topics, r.reads.copied.Load(), later)
		}
	})
}

func TestARegistrationHeldWhileAnotherWriteMovesTheRecordAnswers503AndItsRetryLands(t *testing.T) {
	t.Parallel()
	const kept, added = "notifications.team.moved-kept", "notifications.team.moved-added"
	s := newCauseSession(t, "moved_during_hold")
	r := newReconcileRig(t, nil, nil)
	r.registerOK(t, s, kept)
	reached, release := r.holdRecordWrite(t, s.id, nil)
	answer := r.register(t, s, kept, added)
	testwait.Receive(t, "the held registration's record write", reached)
	late := r.unsubscribe(t, s, "notifications.team.moved-never")
	if code := testwait.Receive(t, "the unsubscribe's answer before the held registration resumes", late); code != http.StatusOK {
		t.Fatalf("the unsubscribe answered %d", code)
	}
	close(release)
	got := testwait.Receive(t, "the held registration's answer", answer)
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "1" {
		t.Errorf("the held registration answered %d with Retry-After %q: %s; want the retryable 503, since a write moved the record during its hold", got.Code, got.Header().Get("Retry-After"), got.Body.String())
	}
	r.registerOK(t, s, kept, added)
	if topics, _ := r.record(t, s.id); !slices.Contains(topics, added) {
		t.Errorf("after the registration's retry the record holds %v; want %s", topics, added)
	}
}

type registrationProofStreams struct {
	jetstream.JetStream
	armed atomic.Bool
	read  func(context.Context) error
}

func (s *registrationProofStreams) wrap(kv bus.KeyValue) bus.KeyValue {
	s.JetStream = kv.Streams()
	return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), s)
}

func (s *registrationProofStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if name == "KV_"+bus.KnownSessionBucket && s.armed.CompareAndSwap(true, false) {
		if err := s.read(ctx); err != nil {
			return nil, err
		}
	}
	return s.JetStream.Stream(ctx, name)
}

func TestARegistrationsOptionalProofReadSharesItsFinalDeadline(t *testing.T) {
	t.Parallel()
	for _, slow := range []bool{true, false} {
		t.Run(fmt.Sprintf("proof_read_times_out_%t", slow), func(t *testing.T) {
			t.Parallel()
			const budget, topic = time.Second, "notifications.team.proof-bound"
			clk := clocktest.New(time.Now())
			final := clk.Now().Add(budget + knownRecordWriteBound())
			rows := &rowReads{}
			streams := &registrationProofStreams{}
			c := newCauseCase(t, causeRigConfig{
				storeOptions: []store.OpenOption{store.WithBucketWrap(rows.wrap)},
				knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(streams.wrap)},
			})
			c.a.relays.setOwned(false)
			c.a.deps.clock, c.a.deps.registrationBudget = clk, budget
			s := newCauseSession(t, "proof_bound", topic)
			s.caller = &ciphertoken.Caller{
				Session: s.id, Person: "proof@example.com", ProjectScope: ciphertoken.ProjectScopePerson,
				Projects: []string{"INFRA"}, KeyThumbprint: "the-registration-key",
			}
			var proofRead atomic.Bool
			streams.read = func(ctx context.Context) error {
				proofRead.Store(true)
				if !slow {
					return nil
				}
				clk.Set(final)
				if ctx.Err() == nil {
					clk.Advance(knownRecordLeaderRead)
				}
				testwait.Receive(t, "the optional proof read to end at its own bound", ctx.Done())
				return ctx.Err()
			}
			var attempts atomic.Int32
			c.a.known.SetRegistrationWriteFault(func(_ context.Context, target string, _ []byte) error {
				if target != s.id {
					return nil
				}
				switch attempts.Add(1) {
				case 1:
					return natsgo.ErrTimeout
				case 2:
					clk.Set(final.Add(-260 * time.Millisecond))
					rows.arm(s.id, func(context.Context) { clk.Advance(240 * time.Millisecond) }, nil, func() { streams.armed.Store(true) })
				}
				return nil
			})
			t.Cleanup(func() { c.a.known.SetRegistrationWriteFault(nil) })
			got := c.a.send(http.MethodPost, subscribeRoute, s.encoded(t, s.body), s.caller)
			requireStatus(t, got, http.StatusOK, "the registration whose optional proof may time out")
			if !proofRead.Load() || attempts.Load() != 2 {
				t.Errorf("proof read reached %t after %d attempts; want the optional read after the committed retry", proofRead.Load(), attempts.Load())
			}
			if clk.Now().After(final) {
				t.Errorf("the whole registration answered %v past final", clk.Now().Sub(final))
			}
			var answer listenerwire.SubscribeResponse
			if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if slow && (answer.RegistrationProof != "" || answer.RegistrationProofBucket != "" || answer.RegistrationProofRevision != nil) {
				t.Errorf("the timed-out optional read returned proof metadata: %+v", answer)
			}
			if !slow && (answer.RegistrationProof == "" || answer.RegistrationProofBucket == "" || answer.RegistrationProofRevision == nil) {
				t.Errorf("the immediate proof control omitted proof metadata: %+v", answer)
			}
			record, found, err := c.a.known.Read(testwait.Context(t), s.id)
			if err != nil || !found || record.KeyThumbprint != s.caller.KeyThumbprint || !slices.Contains(record.Topics, topic) {
				t.Errorf("the committed keyed record is %+v, found %t, error %v", record, found, err)
			}
		})
	}
}
