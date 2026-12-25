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

// faultedTimes are HF1's hold times, which the other hold fault runs share.
var faultedTimes = holdTimes{ttl: 6 * time.Second, renewal: 4 * time.Second, attempt: 10 * time.Second, readAgain: 16 * time.Second, bound: 26 * time.Second}

// attemptWrite is one write of the bucket's stream that a held attempt sent: its subject, its
// KV-Operation, the revision it expected, when it was sent and its answer.
type attemptWrite struct {
	subject, op, expected string
	sent                  time.Time
	err                   error
}

// holdEnd is the hold's delete at an attempt's end: the revision it expected and when it was tried.
type holdEnd struct {
	revision uint64
	at       time.Time
}

// faultedRenewal is a hold fault run of case (42) at faultedTimes: replica a, whose pass refuses its
// first collection record of context c, so the pass holds c, and holds the held attempt's record
// until release once ready; the hold's first put, last; the pass's end on done; full closed once
// the full bucket has refused a renewal; and every write of the bucket's stream the attempt sent,
// each renewal try's time and each delete of the hold.
type faultedRenewal struct {
	r       *rig
	a       *replica
	c       *contextClient
	last    bus.SubjectMessage
	done    chan error
	ready   chan struct{}
	release func()
	full    chan struct{}

	mu      sync.Mutex
	writes  []attemptWrite
	tries   []time.Time
	deletes []holdEnd
}

// startFaultedRenewal starts a hold fault run on a rig of config and returns once its held attempt
// holds the context and has reached its record. renewing, where set, answers each renewal try in
// place of its put: nil sends the put, an error answers the try with it and sends nothing.
func startFaultedRenewal(t *testing.T, config rigConfig, renewing func() error) *faultedRenewal {
	t.Helper()
	f := &faultedRenewal{r: newRig(t, config), done: make(chan error, 1), ready: make(chan struct{}), full: make(chan struct{})}
	clock := &collectionClock{}
	var armed atomic.Bool
	var records atomic.Int64
	resume := make(chan struct{})
	f.release = sync.OnceFunc(func() { close(resume) })
	t.Cleanup(f.release)
	refused := sync.OnceFunc(func() { close(f.full) })
	f.a = f.r.start("a", 0, replicaConfig{now: clock.now, configure: faultedTimes.configure, hooks: catchup.Hooks{
		CollectionRecordWriting: func(ctx context.Context, _ string) error {
			if !armed.Load() {
				return nil
			}
			switch records.Add(1) {
			case 1:
				return bus.ErrSubjectInFlight
			case 2:
				close(f.ready)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-resume:
				}
			}
			return nil
		},
		ConditionalWrite: func(_ context.Context, kind, _ string, revision uint64) error {
			if !armed.Load() {
				return nil
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			switch kind {
			case "hold-renewal":
				f.tries = append(f.tries, time.Now())
				if renewing != nil {
					return renewing()
				}
			case "hold-delete":
				f.deletes = append(f.deletes, holdEnd{revision: revision, at: time.Now()})
			}
			return nil
		},
		ClientDialed: func(client *bus.Client) {
			client.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if !armed.Load() || write.Stream != catchuptest.ContextRecordsStream {
					return real()
				}
				sent := time.Now()
				ack, err := real()
				op := headerValueOf(write.Header, "KV-Operation")
				f.mu.Lock()
				f.writes = append(f.writes, attemptWrite{subject: write.Subject, op: op, expected: headerValueOf(write.Header, "Nats-Expected-Last-Subject-Sequence"), sent: sent, err: err})
				f.mu.Unlock()
				if strings.HasSuffix(write.Subject, ".hold") && op == "" && errors.Is(err, bus.ErrBucketFull) {
					refused()
				}
				return ack, err
			})
		},
	}})
	f.c = f.r.contextOf(1, rigSession, 0)
	f.c.registered()
	f.c.followed(alphaTopic)
	f.c.unfollowed(alphaTopic)
	clock.advance(73 * time.Hour)
	pass := collectionAttempt(t, passCollector(f.a), f.c.ctx)
	armed.Store(true)
	go func() { f.done <- pass.Collect(testnats.Context(t)) }()
	testwait.Receive(t, "the held attempt before its second record", f.ready)
	f.last = awaitContextHeld(t, f.r, f.c)
	return f
}

// sentWrites is every write of the bucket's stream the held attempt sent so far, in the order their
// answers came.
func (f *faultedRenewal) sentWrites() []attemptWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]attemptWrite(nil), f.writes...)
}

// ends is each renewal try's time and each delete of the hold so far.
func (f *faultedRenewal) ends() ([]time.Time, []holdEnd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.tries...), append([]holdEnd(nil), f.deletes...)
}

// fullRenewal is the place in writes of the first renewal of f's hold that the full bucket refused,
// -1 for none.
func (f *faultedRenewal) fullRenewal(writes []attemptWrite) int {
	for n, write := range writes {
		if write.subject == f.last.Subject && write.op == "" && errors.Is(write.err, bus.ErrBucketFull) {
			return n
		}
	}
	return -1
}

// HF2 of catchup-v-records case (42): the bucket is held full from just after the hold's first put
// lands, and the test frees room once the full bucket has refused a renewal, before the hold lapses.
// The next renewal lands on the revision of the hold's own last put, the attempt sends no other
// write between the refusal and that landing, and the attempt goes on: its writes resume after the
// landing, and it collects the context, counted landed.
func TestAHoldsRenewalThatLandsOnceRoomFreesBeforeTheLapseLetsTheAttemptGoOn(t *testing.T) {
	f := startFaultedRenewal(t, rigConfig{store: limitedContextRecords}, nil)
	free := fillContextRecords(t, f.r)
	t.Cleanup(free)
	f.release()
	testwait.Receive(t, "the first renewal the full bucket refuses", f.full)
	free()
	if err := testwait.Receive(t, "the held attempt after room frees", f.done); err != nil {
		t.Fatalf("the held attempt whose renewal can land before the lapse = %v, want it to go on and collect", err)
	}
	writes := f.sentWrites()
	refused := f.fullRenewal(writes)
	landed := -1
	for n := refused + 1; refused >= 0 && n < len(writes); n++ {
		if writes[n].subject == f.last.Subject && writes[n].op == "" && writes[n].err == nil {
			landed = n
			break
		}
	}
	if landed < 0 {
		t.Fatalf("no renewal landed after the full bucket refused one: %+v", writes)
	}
	if want := fmt.Sprint(f.last.Sequence); writes[landed].expected != want {
		t.Errorf("the renewal that landed expected revision %s, want the hold's own last put %s", writes[landed].expected, want)
	}
	for _, write := range writes[refused+1 : landed] {
		if write.subject != f.last.Subject {
			t.Errorf("the attempt sent %s after its refused renewal, before a renewal landed", write.subject)
		}
	}
	resumed := false
	for _, write := range writes[landed+1:] {
		resumed = resumed || write.subject != f.last.Subject
	}
	if !resumed {
		t.Errorf("the attempt sent no write but its hold's after its renewal landed: %+v", writes[landed+1:])
	}
	holdsCounted(t, f.a.service, "landed")
	collectionDeleted(t, f.r, collectionTopic(t, f.c.ctx, alphaTopic), "72h")
}

// HF3 of case (42): the bucket is held full from just after the hold's first put lands; the test
// frees room once the hold has lapsed by its TTL, and only then lets the attempt's collection record
// go on. The next renewal try is refused on its revision, the attempt ends as hold_lost, and it sends
// no write after the purge but that try and its one conditional delete of the hold. From the first
// renewal the full bucket refused until one try after the purge, the seam answers each renewal try
// as that refusal and sends nothing, so no try reaches the server between the lapse and the purge
// and the attempt waits a whole retry interval with room free before its next try.
func TestAHoldsRenewalAfterTheLapseIsRefusedOnItsRevisionThoughRoomFreed(t *testing.T) {
	var refusing, once atomic.Bool
	f := startFaultedRenewal(t, rigConfig{store: limitedContextRecords}, func() error {
		if refusing.Load() || once.CompareAndSwap(true, false) {
			return bus.ErrBucketFull
		}
		return nil
	})
	free := fillContextRecords(t, f.r)
	t.Cleanup(free)
	testwait.Receive(t, "the first renewal the full bucket refuses", f.full)
	refusing.Store(true)
	testwait.Until(t, "the hold to lapse by its TTL", func() (bool, bool) {
		_, held := collectionKey(t, f.r, holdKey(t, f.c))
		return held, !held
	})
	free()
	purged := time.Now()
	f.release()
	once.Store(true)
	refusing.Store(false)
	if err := testwait.Receive(t, "the held attempt after the purge", f.done); !errors.Is(err, bus.ErrWrongLastSequence) {
		t.Errorf("the held attempt whose hold lapsed before room freed = %v, want its renewal's revision refusal", err)
	}
	t.Logf("the hold's first put landed at %s, room freed %s after it", f.last.Time.Format(time.RFC3339Nano), purged.Sub(f.last.Time))
	var renewals, deletes int
	for _, write := range f.sentWrites() {
		switch {
		case write.sent.Before(purged):
		case write.subject != f.last.Subject:
			t.Errorf("the attempt sent %s after the purge", write.subject)
		case write.op == "DEL":
			deletes++
		default:
			renewals++
			if !errors.Is(write.err, bus.ErrWrongLastSequence) {
				t.Errorf("the renewal try after the purge was answered %v, want its revision refusal", write.err)
			}
		}
	}
	if renewals != 1 || deletes != 1 {
		t.Errorf("after the purge the attempt sent %d renewal tries and %d deletes of its hold, want one of each", renewals, deletes)
	}
	holdsCounted(t, f.a.service, "hold_lost")
}

// HF4 of case (42): the bucket has room, and the pinned proxy holds back every renewal of the
// attempt, its write and so its answer, from the hold's second put on, while every other read and
// write is answered. From the first held renewal the attempt sends no write but renewal tries and,
// at its end, the hold's delete, conditional on the revision of the hold's last landed put, its
// first; it ends at T_a as timed_out, with no renewal try after its end.
func TestAHoldsUnansweredRenewalsEndTheAttemptAtTa(t *testing.T) {
	f := startFaultedRenewal(t, rigConfig{}, nil)
	renewals := f.a.pinned.Withhold(f.last.Subject, string(f.last.Data))
	t.Cleanup(renewals.Drop)
	testwait.Receive(t, "the first renewal at the pinned proxy", renewals.Held())
	f.release()
	err := testwait.Receive(t, "the held attempt whose renewals go unanswered", f.done)
	ended := time.Now()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held attempt whose renewals go unanswered = %v, want T_a", err)
	}
	if elapsed := ended.Sub(f.last.Time); elapsed < faultedTimes.attempt {
		t.Errorf("the held attempt ended %s after the hold's first put, before T_a %s", elapsed, faultedTimes.attempt)
	}
	tries, deletes := f.ends()
	if len(tries) < 2 {
		t.Fatalf("the attempt tried its renewal %d times, want it tried again", len(tries))
	}
	for _, write := range f.sentWrites() {
		if !write.sent.Before(tries[0]) && write.subject != f.last.Subject {
			t.Errorf("the attempt whose renewals go unanswered sent %s after its first renewal", write.subject)
		}
	}
	if len(deletes) != 1 || deletes[0].revision != f.last.Sequence {
		t.Fatalf("the attempt's deletes of its hold = %+v, want one, conditional on the hold's first put %d", deletes, f.last.Sequence)
	}
	for _, try := range tries {
		if !try.Before(deletes[0].at) {
			t.Errorf("a renewal try at %s came after the attempt's end, its hold's delete at %s", try.Format(time.RFC3339Nano), deletes[0].at.Format(time.RFC3339Nano))
		}
	}
	holdsCounted(t, f.a.service, "timed_out")
}

func TestAnUnansweredRenewalSuspendsWritesUntilItLandsOrLosesTheHold(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			hold := holdTimes{ttl: 12 * time.Second, renewal: 4 * time.Second}
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			var armed, unanswered, suspended, refuseAgain atomic.Bool
			var tries, renewals, protected, deletes, firsts, refusedAt atomic.Int64
			var firstExpected, retryExpected atomic.Uint64
			var mu sync.Mutex
			var stamps []time.Time
			refused := make(chan time.Time, 1)
			asides := make(chan struct{}, 1)
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(release)
			a := r.start("a", 0, replicaConfig{now: clock.now, configure: hold.configure, hooks: catchup.Hooks{
				CollectionRecordWriting: func(ctx context.Context, _ string) error {
					if !armed.Load() {
						return nil
					}
					if refuseAgain.CompareAndSwap(true, false) {
						refusedAt.Store(protected.Load())
						return bus.ErrSubjectInFlight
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
					switch kind {
					case "hold-delete":
						deletes.Add(1)
					case "hold-first":
						firsts.Add(1)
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
				ContextSetAside: func(context.Context, string, string) {
					select {
					case asides <- struct{}{}:
					default:
					}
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
				newer := collectionPresent(t, r, holdKey(t, c))
				if newer.Sequence <= last.Sequence {
					t.Errorf("landed unanswered renewal did not advance revision %d", last.Sequence)
				}
				next := collectionAttempt(t, passCollector(a), c.ctx)
				puts := firsts.Load()
				refuseAgain.Store(true)
				ctx, cancel := context.WithCancel(testnats.Context(t))
				defer cancel()
				again := make(chan error, 1)
				go func() { again <- next.Collect(ctx) }()
				select {
				case <-asides:
					if age := time.Since(newer.Time); age >= hold.ttl {
						t.Errorf("the next pass set the context aside %s after the landed renewal, past its %s TTL", age, hold.ttl)
					}
					cancel()
					testwait.Receive(t, "the next pass once it set the context aside", again)
				case err := <-again:
					t.Errorf("the next pass before the landed renewal's TTL ended (%v) without setting the held context aside", err)
				case <-ctx.Done():
					t.Fatal("the next pass before the landed renewal's TTL did not set the held context aside")
				}
				if n := firsts.Load() - puts; n != 0 {
					t.Errorf("the next pass before the landed renewal's TTL put %d holds over it, want none", n)
				}
				if n := protected.Load() - refusedAt.Load(); n != 0 {
					t.Errorf("the next pass before the landed renewal's TTL sent %d protected writes, want none", n)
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
