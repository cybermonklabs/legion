//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	shortReadWaitBound = 3 * time.Second
	shortReadsBound    = shortReadWaitBound
	shortLandingWait   = time.Second
	shortRequestTime   = shortReadWaitBound + shortLandingWait
	shortDrainPast     = time.Second
	shortDrainLimit    = shortRequestTime + shortDrainPast
)

func shortRequestTimes(c *catchup.Config) {
	catchup.SetStoredReadWaitBound(c, shortReadWaitBound)
	catchup.SetStoredReadReadsBound(c, shortReadsBound)
	catchup.SetDrainPastRequestTime(c, shortDrainPast)
	c.Settings.LandingWait = shortLandingWait
	c.Settings.RequestTime = shortRequestTime
	c.Settings.DrainLimit = shortDrainLimit
}

func TestChangesOfOneContextOnOneReplicaRunOneAtATime(t *testing.T) {
	r := newRig(t, rigConfig{})
	var enabled atomic.Bool
	var active atomic.Int64
	var overlap atomic.Bool
	var held atomic.Bool
	first, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		ChangeStarted: func(context.Context, string, string) {
			if enabled.Load() {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				if held.CompareAndSwap(false, true) {
					close(first)
					<-gate
				}
			}
		},
		ChangeEnded: func(context.Context, string, string) {
			if enabled.Load() {
				active.Add(-1)
			}
		},
	}})
	t.Cleanup(release)
	b := r.start("b", 1, replicaConfig{})
	catchup.StopContextEndpointsForTest(b.service)
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	enabled.Store(true)
	done := make(chan collectionResponse, 20)
	begin := make(chan struct{})
	for i := range 20 {
		request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{fmt.Sprintf("notifications.test.serial.%d", i)}}
		body := encode(t, request)
		go func() {
			<-begin
			done <- testwait.Receive(t, "a serialized change", collectionAsync(c, listenerwire.CatchupVerbFollow, body))
		}()
	}
	close(begin)
	testwait.Receive(t, "the first change's step 1", first)
	testwait.Until(t, "the 20 changes at the replica, or a second change in step 1", func() (int64, bool) {
		n := counter(t, a.service, inFlightSeries)
		return n, n >= 20 || overlap.Load()
	})
	release()
	for range 20 {
		answer := testwait.Receive(t, "each serialized change's answer", done)
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		if _, err := native.DecodeContextCommitAnswer(answer.body); err != nil {
			t.Fatalf("change answered %s: %v", answer.body, err)
		}
	}
	if overlap.Load() || active.Load() != 0 {
		t.Fatalf("step 1 overlapped: %v, active changes %d", overlap.Load(), active.Load())
	}
}

func TestAChangeHeldPastItsRequestTimeWritesNothingOnTheHeadSubject(t *testing.T) {
	for _, point := range []string{"text", "commit"} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			var armed atomic.Bool
			began := make(chan time.Time, 1)
			sends := &recorder[time.Time]{}
			var headSubject string
			r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{
				ChangeStarted: func(ctx context.Context, _, _ string) {
					if armed.Load() {
						deadline := catchup.HeadWriteDeadlineForTest(ctx)
						if remaining := time.Until(deadline); remaining > shortRequestTime {
							t.Errorf("head-write deadline is %s from step 1, past request_time %s", remaining, shortRequestTime)
						}
						began <- deadline.Add(-shortRequestTime)
					}
				},
				BucketSending: func(_ context.Context, subject string, batch bool) error {
					if armed.Load() && (point == "text" && batch || point == "commit" && subject == headSubject) {
						sends.add(time.Now())
						return bus.ErrSubjectInFlight
					}
					return nil
				},
			}})
			b := r.start("b", 1, replicaConfig{})
			catchup.StopContextEndpointsForTest(b.service)
			c := r.contextOf(1, rigSession, 0)
			if point == "commit" {
				c.registered(betaTopic)
				c.unfollowed(betaTopic)
			} else {
				c.registered()
			}
			headSubject = catchuptest.HeadKey(t, c.sid, c.ctx)
			before := r.writer.Head(c.sid, c.ctx).Revision
			change := newChangeID()
			armed.Store(true)
			done := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: change, Topics: []string{betaTopic}}))
			start := testwait.Receive(t, "the change's step 1", began)
			answer := testwait.Receive(t, "the request_time refusal", done)
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			refusal, err := native.DecodeContextRefusal(answer.body)
			if err != nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != 1000 {
				t.Fatalf("follow answered %s (%v), want unavailable with 1000 ms", answer.body, err)
			}
			if elapsed := time.Since(start); elapsed < shortRequestTime {
				t.Errorf("follow answered after %s, before request_time", elapsed)
			}
			if got := r.writer.Head(c.sid, c.ctx); got.Revision != before {
				t.Errorf("refused change moved the head from %d to %+v", before, got)
			}
			if n := commitsOf(r, c, change); n != 0 {
				t.Errorf("refused change left %d commits", n)
			}
			if point == "text" {
				if msg, held := collectionKey(t, r, collectionTopic(t, c.ctx, betaTopic)); held {
					t.Errorf("the refused text store left %+v", msg)
				}
				follower, _ := indexKeysOf(t, c, betaTopic, false)
				if msg, held := collectionKey(t, r, follower); held {
					t.Errorf("the refused text batch left its index key %+v", msg)
				}
			}
			if times := sends.all(); len(times) < 2 {
				t.Fatalf("only %d sends, want resends within request_time", len(times))
			} else {
				for _, sent := range times {
					if sent.After(start.Add(shortRequestTime)) {
						t.Errorf("send at %s after step 1, past request_time", sent.Sub(start))
					}
				}
			}
		})
	}
}

func TestASecondChangeOfAContextWaitsForItsTurnOnOneReplica(t *testing.T) {
	r := newRig(t, rigConfig{})
	hold := newBucketHold()
	t.Cleanup(hold.end)
	started := &recorder[string]{}
	var armed atomic.Bool
	r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		hold.writing(ctx, subject)
		if ctx.Err() != nil {
			<-hold.release
		}
	}, ChangeStarted: func(_ context.Context, _, cid string) {
		if armed.Load() {
			started.add(cid)
		}
	}}})
	c, other := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	c.registered()
	other.registered()
	armed.Store(true)
	hold.arm("$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, c.ctx, betaTopic))
	first := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}))
	testwait.Receive(t, "the first follow's held step 1", hold.reached)
	secondChange := newChangeID()
	arrived := time.Now()
	second := collectionAsync(c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: secondChange, Topics: []string{alphaTopic}}))
	other.followed(alphaTopic)
	response := testwait.Receive(t, "the queued follow's answer", second)
	if time.Since(arrived) < shortRequestTime {
		t.Error("the queued change answered before request_time from its arrival")
	}
	refusal, err := native.DecodeContextRefusal(response.body)
	if response.err != nil || err != nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != 1000 {
		t.Fatalf("queued follow = %s, %v, %v", response.body, response.err, err)
	}
	if n := commitsOf(r, c, secondChange); n != 0 {
		t.Errorf("queued follow left %d commits", n)
	}
	count := 0
	for _, cid := range started.all() {
		if cid == c.ctx {
			count++
		}
	}
	if count > 1 {
		t.Errorf("%d changes began step 1 while the first held it", count)
	}
	hold.end()
	testwait.Receive(t, "the first follow's end", first)
}

func TestABusyBatchIsSentAgainOnlyWithinTheRequestTime(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed atomic.Bool
	sends := &recorder[time.Time]{}
	began := make(chan time.Time, 1)
	r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{
		ChangeStarted: func(ctx context.Context, _, _ string) {
			if armed.Load() {
				deadline := catchup.HeadWriteDeadlineForTest(ctx)
				began <- deadline.Add(-shortRequestTime)
			}
		},
		BucketSending: func(_ context.Context, subject string, batch bool) error {
			if armed.Load() && batch && strings.Contains(subject, ".h.") {
				sends.add(time.Now())
				return bus.ErrBatchBusy
			}
			return nil
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest()
	request = acknowledging(request, challenged(t, "the initial registration", c.registerWith(request)).Challenge)
	armed.Store(true)
	answer := collectionAsync(c, listenerwire.CatchupVerbRegister, encode(t, request))
	start := testwait.Receive(t, "the registration's step 1", began)
	response := testwait.Receive(t, "the busy batch's unavailable answer", answer)
	refusal, err := native.DecodeContextRefusal(response.body)
	if response.err != nil || err != nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != 1000 {
		t.Fatalf("busy batch answered %s (%v, %v)", response.body, response.err, err)
	}
	if time.Since(start) < shortRequestTime {
		t.Error("busy batch answered before request_time")
	}
	if times := sends.all(); len(times) < 2 {
		t.Fatalf("batch sent %d times, want resends", len(times))
	} else {
		for _, sent := range times {
			if sent.After(start.Add(shortRequestTime)) {
				t.Errorf("batch sent after request_time: %s", sent.Sub(start))
			}
		}
	}
	if n := commitsOf(r, c, request.Change); n != 0 {
		t.Errorf("busy batch left %d commits", n)
	}
}

func TestAStoredReadSendsNoHeadWriteAfterItsRequestTime(t *testing.T) {
	requestHeadDeadline(t, false)
}

func TestATailCheckSendsNoHeadWriteAfterItsRequestTime(t *testing.T) {
	requestHeadDeadline(t, true)
}

func requestHeadDeadline(t *testing.T, tail bool) {
	t.Helper()
	for _, point := range []string{"confirmation", "read fence"} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			unconfirmedRegistration(t, r, c)
			if point == "read fence" {
				if tail {
					h := r.writer.Head(c.sid, c.ctx)
					v := *h.Value
					v.Lost = listenerwire.CatchupLostKept
					r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
				} else {
					h := r.writer.Head(c.sid, c.ctx)
					r.writer.Confirm(c.sid, c.ctx, *h.Value, h.Revision, r.writer.Landed(c.sid, c.ctx, h.Revision))
				}
			}
			headBefore := r.writer.Head(c.sid, c.ctx).Revision
			fenceBefore, _ := collectionKey(t, r, fenceKeyOf(t, c.sid))
			held := make(chan struct{}, 1)
			heldAt := make(chan time.Time, 1)
			target := catchuptest.HeadKey(t, c.sid, c.ctx)
			if point == "read fence" {
				target = fenceSubject(t, c.sid)
			}
			a := r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
				if subject == target {
					select {
					case held <- struct{}{}:
						deadline, _ := ctx.Deadline()
						heldAt <- deadline
					default:
					}
					<-ctx.Done()
				}
			}}})
			var done <-chan asked[listenerwire.CatchupStoredReadAnswer]
			var tailDone <-chan asked[listenerwire.CatchupTailAnswer]
			if tail {
				tailDone = askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
			} else {
				r.cover(a)
				done = askAsync[listenerwire.CatchupStoredReadAnswer](c, listenerwire.CatchupVerbRead, encode(t, readSince(alphaTopic, time.Now().Add(-time.Hour), 1)))
			}
			testwait.Receive(t, "the head-subject write held until request_time", held)
			bound := testwait.Receive(t, "the held request's head-write deadline", heldAt)
			var refusal *listenerwire.CatchupRefusal
			if tail {
				answer := testwait.Receive(t, "the tail's refusal", tailDone)
				if answer.err != nil {
					t.Fatal(answer.err)
				}
				refusal = answer.answer.Refusal
			} else {
				answer := testwait.Receive(t, "the stored read's refusal", done)
				if answer.err != nil {
					t.Fatal(answer.err)
				}
				refusal = answer.answer.Refusal
			}
			if time.Now().Before(bound) {
				t.Errorf("held head write answered before request_time %s", bound)
			}
			if refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != 1000 {
				t.Fatalf("held %s answered %+v", point, refusal)
			}
			if got := r.writer.Head(c.sid, c.ctx); got.Revision != headBefore {
				t.Errorf("request moved head from %d to %+v", headBefore, got)
			}
			if got, _ := collectionKey(t, r, fenceKeyOf(t, c.sid)); got.Sequence != fenceBefore.Sequence {
				t.Errorf("request moved fence from %d to %d", fenceBefore.Sequence, got.Sequence)
			}
		})
	}
}

// A stored read admitted just before a stop is answered within the drain the program's drain limit
// bounds, at the least limit the start rule takes, request_time plus the drain's margin, as at the
// defaults, whatever of the read the replica holds past the limit. In the "read fence" row the stop
// ends the read's wait at once, and the read then sends its read fence, which the replica holds
// until its context ends. In the "page read" row the replica holds the read's first page read,
// made before its wait, until its context ends, and the stop comes during it. Either way the read's
// context ends at its request_time from its admission (readBounds), before its wait's end and the
// bound of its reads past it, and the read answers unavailable then. The stop runs as the program's
// does (serviceboot.Run): Stop under a context that ends at the drain limit. So the read is
// answered and Stop returns nil, after the read's request_time and before the limit; under a drain
// limit below request_time, or a read bounded only by its wait's end and the bound of its reads
// past it, Stop returns at its limit with the read unanswered.
func TestAStoredReadAdmittedBeforeAStopIsAnsweredWithinTheDrainLimit(t *testing.T) {
	for _, point := range []string{"read fence", "page read"} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			unconfirmedRegistration(t, r, c)
			h := r.writer.Head(c.sid, c.ctx)
			r.writer.Confirm(c.sid, c.ctx, *h.Value, h.Revision, r.writer.Landed(c.sid, c.ctx, h.Revision))
			fence := fenceSubject(t, c.sid)
			ready := make(chan struct{}, 1)
			held := make(chan time.Time, 1)
			hold := func(ctx context.Context) {
				select {
				case held <- catchup.HeadWriteDeadlineForTest(ctx):
				default:
				}
				<-ctx.Done()
			}
			var paged atomic.Bool
			a := r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{
				ReadWaits: func(_ context.Context, subject string) {
					if point == "read fence" && subject == alphaTopic {
						select {
						case ready <- struct{}{}:
						default:
						}
					}
				},
				PagePassed: func(ctx context.Context, subject string, _ uint64, pass int, _ bool) {
					if point == "page read" && subject == alphaTopic && pass == 1 && paged.CompareAndSwap(false, true) {
						ready <- struct{}{}
						hold(ctx)
					}
				},
				BucketWriting: func(ctx context.Context, subject string) {
					if point == "read fence" && subject == fence {
						hold(ctx)
					}
				},
			}})
			r.cover(a)
			read := askAsync[listenerwire.CatchupStoredReadAnswer](c, listenerwire.CatchupVerbRead, encode(t, waiting(readSince(alphaTopic, time.Now(), 1), native.StoredReadMaxWaitMs)))
			testwait.Receive(t, "the stored read in its "+point, ready)

			type drain struct {
				err error
				at  time.Time
			}
			drained := make(chan drain, 1)
			stopped := time.Now()
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), shortDrainLimit)
				defer cancel()
				err := a.service.Stop(ctx)
				drained <- drain{err: err, at: time.Now()}
			}()
			deadline := testwait.Receive(t, "the held "+point+" of the stopped read", held)
			if admitted := stopped.Sub(deadline.Add(-shortRequestTime)); admitted > 5*time.Second {
				t.Fatalf("the read was admitted %s before the stop, want at most 5s", admitted)
			}
			end := testwait.Receive(t, "the stop", drained)
			answer, answered := testwait.Within(read, 2*time.Second)
			if end.err != nil || !answered {
				t.Fatalf("the stop under %s %s returned %s after it began (%v), the stored read admitted before it answered: %t; want the read answered at its request_time, %s after the stop began, and the stop returned nil within the limit",
					catchup.DrainLimitSetting, shortDrainLimit, end.at.Sub(stopped), end.err, answered, deadline.Sub(stopped))
			}
			if end.at.Before(deadline) {
				t.Errorf("the stop returned %s after it began, before the read's request_time %s after it", end.at.Sub(stopped), deadline.Sub(stopped))
			}
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			if refusal := answer.answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != 1000 {
				t.Fatalf("the read held to its request_time answered %+v, want unavailable with 1000 ms", refusal)
			}
		})
	}
}
