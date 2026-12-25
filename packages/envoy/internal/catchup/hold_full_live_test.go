//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
)

type heldWriteResult struct {
	subject string
	op      string
	err     error
	at      time.Time
}

func TestAHeldAttemptAtAFullBucketEndsAtItsFirstRenewalAfterTheHoldLapses(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	hold := holdTimes{ttl: 6 * time.Second, renewal: 4 * time.Second, attempt: 10 * time.Second, readAgain: 16 * time.Second, bound: 26 * time.Second}
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	ready, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	var mu sync.Mutex
	var writes []heldWriteResult
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch tries.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(ready)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-resume:
				}
			}
			return nil
		},
		ClientDialed: func(client *bus.Client) {
			client.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				ack, err := real()
				if armed.Load() && write.Stream == catchuptest.ContextRecordsStream {
					mu.Lock()
					writes = append(writes, heldWriteResult{subject: write.Subject, op: headerValueOf(write.Header, "KV-Operation"), err: err, at: time.Now()})
					mu.Unlock()
				}
				return ack, err
			})
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(a), c.ctx)
	armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held attempt before its second record", ready)
	last := awaitContextHeld(t, r, c)
	free := fillContextRecords(t, r)
	t.Cleanup(free)
	release()
	err := testwait.Receive(t, "the first renewal after the hold lapses", done)
	if !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Fatalf("full-bucket held attempt = %v, want the renewal's revision refusal", err)
	}
	ended := time.Now()
	mu.Lock()
	results := append([]heldWriteResult(nil), writes...)
	mu.Unlock()
	landed := last.Time
	var refused bool
	var deletes, renewals int
	for _, write := range results {
		if !refused && write.subject == last.Subject && write.op == "" && write.err == nil {
			landed = write.at
		}
		if write.subject == last.Subject && write.op == "" && errors.Is(write.err, bus.ErrBucketFull) {
			refused = true
		}
		if !refused {
			continue
		}
		if write.subject != last.Subject {
			t.Errorf("protected write %s after the first refused renewal", write.subject)
		}
		if write.op == "DEL" {
			deletes++
		} else {
			renewals++
		}
		if write.err == nil {
			t.Errorf("write landed after the first full-bucket renewal refusal: %+v", write)
		}
	}
	if !refused || renewals < 2 || deletes != 1 {
		t.Errorf("full-bucket writes: refused=%v renewals=%d deletes=%d, want retries of only renewal and one end-delete", refused, renewals, deletes)
	}
	if elapsed := ended.Sub(landed); elapsed < hold.ttl || elapsed >= hold.attempt {
		t.Errorf("attempt ended %s after its last landed put, want its first renewal after the %s lapse, before T_a %s", elapsed, hold.ttl, hold.attempt)
	}
	holdsCounted(t, a.service, "hold_lost")
	if _, held := collectionKey(t, r, holdKey(t, c)); held {
		t.Fatal("hold still stands after its final put's TTL")
	}
	before := len(a.pinnedSubjects(t))
	free()
	collectionPass(t, passCollector(a))
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if strings.HasSuffix(subject, ".hold") {
			t.Errorf("next uncontended pass wrote a hold: %s", subject)
		}
	}
}

func TestAnUnansweredRenewalSuspendsWritesUntilItLandsOrLosesTheHold(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			hold := holdTimes{ttl: 12 * time.Second, renewal: 4 * time.Second}
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			var armed, unanswered, suspended atomic.Bool
			var tries, renewals, protected, deletes atomic.Int64
			var firstExpected, retryExpected atomic.Uint64
			var mu sync.Mutex
			var stamps []time.Time
			refused := make(chan time.Time, 1)
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(release)
			a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, hooks: catchup.Hooks{
				CollectionRecordWriting: func(ctx context.Context, _ string) error {
					if !armed.Load() {
						return nil
					}
					n := tries.Add(1)
					if n == 1 {
						return bus.ErrSubjectInFlight
					}
					select {
					case <-resume:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
				BucketWriting: func(_ context.Context, subject string) {
					if suspended.Load() && !strings.HasSuffix(subject, ".hold") {
						protected.Add(1)
					}
				},
				ConditionalWrite: func(_ context.Context, kind, _ string, revision uint64) error {
					if kind == "hold-delete" {
						deletes.Add(1)
					}
					if kind != "hold-renewal" {
						return nil
					}
					n := renewals.Add(1)
					if n == 1 {
						firstExpected.Store(revision)
					} else if n == 2 {
						retryExpected.Store(revision)
					}
					mu.Lock()
					stamps = append(stamps, time.Now())
					mu.Unlock()
					return nil
				},
				ClientDialed: func(client *bus.Client) {
					client.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
						if !armed.Load() || !strings.HasSuffix(write.Subject, ".hold") || headerValueOf(write.Header, "KV-Operation") != "" || renewals.Load() == 0 {
							return real()
						}
						if unanswered.CompareAndSwap(false, true) {
							suspended.Store(true)
							if landed {
								ack, err := real()
								if err != nil {
									return ack, err
								}
							}
							refused <- time.Now()
							return bus.StoredAck{}, bus.ErrUnacknowledged
						}
						ack, err := real()
						if err == nil {
							suspended.Store(false)
						}
						return ack, err
					})
				},
			}})
			c := r.contextOf(1, rigSession, 0)
			c.registered()
			c.followed(alphaTopic)
			c.unfollowed(alphaTopic)
			clock.advance(73 * time.Hour)
			pass := collectionAttempt(t, passCollector(a), c.ctx)
			armed.Store(true)
			done := make(chan error, 1)
			go func() { done <- pass.Collect(testnats.Context(t)) }()
			last := awaitContextHeld(t, r, c)
			testwait.Receive(t, "the first renewal's unanswered send", refused)
			release()
			err := testwait.Receive(t, "the held attempt after its renewal retry", done)
			if landed && !errors.Is(err, bus.ErrWrongLastSequence) || !landed && err != nil {
				t.Fatalf("unanswered renewal (landed %v) ended with %v", landed, err)
			}
			if got := protected.Load(); got != 0 {
				t.Errorf("protected writes after unanswered renewal = %d, want none", got)
			}
			if firstExpected.Load() != last.Sequence || retryExpected.Load() != last.Sequence {
				t.Errorf("renewal expected revisions = %d then %d, want %d", firstExpected.Load(), retryExpected.Load(), last.Sequence)
			}
			if got := deletes.Load(); got != 1 {
				t.Errorf("end-delete tried %d times, want once", got)
			}
			mu.Lock()
			times := append([]time.Time(nil), stamps...)
			mu.Unlock()
			if len(times) < 2 {
				t.Fatalf("renewal attempts = %d, want retries", len(times))
			}
			if times[0].Sub(last.Time) < hold.renewal {
				t.Errorf("first renewal after %s, want at least %s", times[0].Sub(last.Time), hold.renewal)
			}
			if times[1].Sub(times[0]) < time.Second {
				t.Errorf("renewal retry after %s, want at least one second", times[1].Sub(times[0]))
			}
			wantOutcome := "landed"
			if landed {
				wantOutcome = "hold_lost"
				if got := collectionPresent(t, r, holdKey(t, c)); got.Sequence <= last.Sequence {
					t.Errorf("landed unanswered renewal did not advance revision %d", last.Sequence)
				}
			} else {
				collectionDeleted(t, r, holdKey(t, c), hold.ttl.String())
			}
			holdsCounted(t, a.service, wantOutcome)
		})
	}
}

func TestARefusedHoldDeleteLeavesTheHoldUntilItsTTL(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	var armed atomic.Bool
	var tries atomic.Int64
	var deletes atomic.Int64
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(context.Context, string) error {
			if armed.Load() && tries.Add(1) == 1 {
				return bus.ErrSubjectInFlight
			}
			return nil
		},
		ConditionalWrite: func(_ context.Context, kind, _ string, _ uint64) error {
			if kind == "hold-delete" {
				deletes.Add(1)
				return bus.ErrBucketFull
			}
			return nil
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	c.followed(alphaTopic)
	c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	armed.Store(true)
	collectionPass(t, passCollector(a))
	holdsCounted(t, a.service, "landed")
	held := collectionPresent(t, r, holdKey(t, c))
	_, refusal := c.followAs(newChangeID(), betaTopic)
	holdRefusal(t, refusal, heldTimes.renewal)
	if value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](held.Data); err != nil || value.Attempt == "" {
		t.Fatalf("refused delete left %s, %v", held.Data, err)
	}
	testwait.Until(t, "the undeleted hold's TTL", func() (bool, bool) {
		_, stands := collectionKey(t, r, holdKey(t, c))
		return stands, !stands
	})
	if deletes.Load() != 1 {
		t.Errorf("end-delete tried %d times, want once", deletes.Load())
	}
	if time.Since(held.Time) < heldTimes.ttl {
		t.Errorf("a refused delete freed the hold before its %s TTL", heldTimes.ttl)
	}
}

// A held attempt whose delete of a chosen key meets a full bucket ends there, counted failed, as an
// attempt whose delete the server refuses does: it sends that delete once and its collection record
// once, waits for no room, and the next pass starts the context again and deletes the key.
func TestAHeldAttemptsKeyDeleteAtAFullBucketEndsTheAttempt(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedContextRecords})
	clock := &collectionClock{}
	var armed atomic.Bool
	var records atomic.Int64
	a := r.start("a", 0, replicaConfig{now: clock.now, configure: heldTimes.configure, hooks: catchup.Hooks{CollectionRecordWriting: func(context.Context, string) error {
		if armed.Load() && records.Add(1) == 1 {
			return bus.ErrSubjectInFlight
		}
		return nil
	}}})
	c := unfollowedContext(r, clock)
	collector := passCollector(a)
	key := collectionTopic(t, c.ctx, alphaTopic)
	var deletes atomic.Int64
	free := func() {}
	catchup.SetCollectorDeletesForTest(collector, func(_ context.Context, subject string) {
		if armed.Load() && subject == "$KV."+native.ContextRecordsBucket+"."+key && deletes.Add(1) == 1 {
			free = fillContextRecords(t, r)
		}
	})
	pass := collectionAttempt(t, collector, c.ctx)
	armed.Store(true)
	err := pass.Collect(testnats.Context(t))
	armed.Store(false)
	free()
	if !errors.Is(err, bus.ErrBucketFull) {
		t.Fatalf("the held attempt = %v, want its key delete's full bucket", err)
	}
	if n := deletes.Load(); n != 1 {
		t.Errorf("the held attempt sent its key delete %d times, want once", n)
	}
	if n := records.Load(); n != 2 {
		t.Errorf("the pass wrote its collection record %d times, want the refused try and the held attempt's", n)
	}
	holdsCounted(t, a.service, "failed")
	collectionPass(t, collector)
	collectionDeleted(t, r, key, "72h")
}
