//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAReaderWhosePendingIsZeroBelowItsCapturedTailKeepsReading(t *testing.T) {
	for _, empty := range []bool{true, false} {
		name := "partial batch"
		if empty {
			name = "empty batch"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=15s"}})
			cid := r.ownContext()
			var copies []uint64
			for range 20 {
				copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
			}
			other := newContext()
			r.writer.Marker("ses_tail_witness", other, native.MarkerRebuildComplete, "", "")
			tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: other})
			var stale atomic.Bool
			restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
				if empty && stale.CompareAndSwap(false, true) {
					return nil, 0, nil
				}
				batch, pending, err := consumer()
				if !empty && len(batch) > 0 && batch[len(batch)-1].Sequence < tail && stale.CompareAndSwap(false, true) {
					pending = 0
				}
				return batch, pending, err
			})
			defer restore()
			c := r.client(1, cid)
			id := newRequestID()
			c.send(own(id, 0))
			answer, end := c.answerOf(id)
			result := resultOf(t, "the read below its tail with stale pending zero", id, answer)
			var got []uint64
			for _, frame := range c.framesOf(id, end) {
				got = append(got, frame.frame.Sequence)
			}
			if !slices.Equal(got, copies) || result.LastFrameSeq != copies[len(copies)-1] || result.TailSeq != copies[len(copies)-1] || result.BoundEnded {
				t.Errorf("stale pending zero: frames %v, answer %s; want copies %v, mailbox tail %d below unrelated stream tail %d, and a completed read", got, encoded(answer), copies, copies[len(copies)-1], tail)
			}
			if !stale.Load() {
				t.Fatal("the reader never met the stale pending answer")
			}
		})
	}
}

func TestAReaderWhosePendingStaysZeroAnswersBoundEnded(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=4s"}})
	cid := r.ownContext()
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	var pulls atomic.Uint64
	restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, _ func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		pulls.Add(1)
		return nil, 0, nil
	})
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	restore()
	result := resultOf(t, "the read whose consumer stays behind", id, answer)
	if !result.BoundEnded || result.TailSeq != tail || result.LastFrameSeq != 0 || result.Gap != nil || len(c.framesOf(id, end)) != 0 || pulls.Load() < 2 {
		t.Errorf("a consumer that stays behind: %s after %d pulls; want bound_ended, tail %d, no frame and no retention gap", encoded(answer), pulls.Load(), tail)
	}
	r.idle(cid)
	id = newRequestID()
	c.send(own(id, 0))
	answer, end = c.answerOf(id)
	result = resultOf(t, "the retry after the consumer catches up", id, answer)
	frames := c.framesOf(id, end)
	if result.BoundEnded || result.LastFrameSeq != tail || len(frames) != 1 || frames[0].frame.Sequence != tail {
		t.Errorf("the retry was answered %s with %d frames; want the retained copy %d", encoded(answer), len(frames), tail)
	}
}

// Catch-up's mailbox reader asks the server for no pending count after a pull that takes no copy
// (bus.WithoutEmptyPullCount), since its captured tail, not a count, ends its read, and its grant
// reads no reader's state: a pull that the reader makes once it has taken the read's one copy, and
// that takes none, sends no CONSUMER.INFO of ENVOY_MAILBOXES on the replica's storage connection,
// and the read answers that copy.
func TestAnEmptyMailboxPullAsksTheServerNoPendingCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := r.ownContext()
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	var emptied atomic.Bool
	restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		batch, pending, err := consumer()
		if err == nil && len(batch) > 0 && emptied.CompareAndSwap(false, true) {
			if again, _, againErr := consumer(); againErr != nil || len(again) != 0 {
				t.Errorf("the pull after the read's one copy took %d copies, %v; want an empty pull", len(again), againErr)
			}
		}
		return batch, pending, err
	})
	defer restore()
	before := len(a.subjects(t))
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	result := resultOf(t, "the read whose reader pulled once more", id, answer)
	if frames := c.framesOf(id, end); result.LastFrameSeq != tail || len(frames) != 1 || frames[0].frame.Sequence != tail {
		t.Errorf("the read was answered %s with %d frames; want the one copy %d", encoded(answer), len(frames), tail)
	}
	if !emptied.Load() {
		t.Fatal("the reader made no empty pull")
	}
	for _, subject := range a.subjects(t)[before:] {
		if strings.HasPrefix(subject, "$JS.API.CONSUMER.INFO."+native.MailboxStream+".") {
			t.Errorf("the replica sent %s after an empty pull of its mailbox reader, want no pending-count read", subject)
		}
	}
}

func TestAReaderWithNoMatchingCopyEndsAtAnUnrelatedTailWithoutAFrame(t *testing.T) {
	v := newViewCase(t, replicaConfig{env: []string{catchup.ReadBoundSetting + "=15s"}})
	tail := v.r.writer.Marker("ses_tail_witness", newContext(), native.MarkerRebuildComplete, "", "")
	for _, request := range []listenerwire.CatchupCatchupRequest{own(newRequestID(), 0), merged(newRequestID(), v.identity, 0)} {
		v.c.send(request)
		answer, end := v.c.answerOf(request.RequestID)
		result := resultOf(t, "the read of an empty view", request.RequestID, answer)
		if result.BoundEnded || result.TailSeq != 0 || result.LastFrameSeq != 0 || len(v.c.framesOf(request.RequestID, end)) != 0 {
			t.Errorf("an empty view was answered %s; want mailbox tail 0 below unrelated stream tail %d and no frame", encoded(answer), tail)
		}
		v.r.idle(v.n)
	}
}

func TestAReaderWhoseNewestItemAnswersNoMessageIsUnavailable(t *testing.T) {
	for _, keepRole := range []bool{false, true} {
		for _, mergedRead := range []bool{false, true} {
			name := "own"
			if mergedRead {
				name = "merged"
			}
			if keepRole {
				name += "/older role copy retained"
			}
			t.Run(name, func(t *testing.T) {
				v := newViewCase(t, replicaConfig{})
				if keepRole {
					v.r.writer.RoleCopy(catchuptest.CopyProject, "reviewer", 0)
				}
				cid := v.n
				filter, err := native.SessionMailboxSubject(rigSession, v.n)
				if err != nil {
					t.Fatal(err)
				}
				if mergedRead {
					cid, filter = v.x, native.SessionMailboxPrefix+rigSession+".*"
				}
				for range 2 {
					v.copyIn(cid, catchuptest.SessionCopy{SourceSeq: v.cut + 1})
				}
				tail := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: newContext()})
				var misses atomic.Uint64
				restore := catchup.AnswerStoreReadsForTest(v.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if read.Stream == native.MailboxStream && read.Subject == filter && read.Seq == 0 {
						misses.Add(1)
						return bus.SubjectMessage{}, bus.ErrNoMessage
					}
					return leader()
				})
				request := func() listenerwire.CatchupCatchupRequest {
					id := newRequestID()
					if mergedRead {
						return merged(id, v.identity, 0)
					}
					return own(id, 0)
				}
				q := request()
				v.c.send(q)
				answer, end := v.c.answerOf(q.RequestID)
				restore()
				refusedUnavailable(t, "the read whose newest item answered no message", q.RequestID, answer)
				if frames := v.c.framesOf(q.RequestID, end); len(frames) != 0 || misses.Load() == 0 {
					t.Errorf("the read whose newest item answered no message sent %d frames after %d missing reads; want none after at least one", len(frames), misses.Load())
				}
				v.r.idle(v.n)
				stream, err := v.r.js.Stream(testnats.Context(t), native.MailboxStream)
				if err != nil {
					t.Fatalf("read %s: %v", native.MailboxStream, err)
				}
				if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(native.SessionMailboxPrefix+">")); err != nil {
					t.Fatalf("purge session mailboxes in %s: %v", native.MailboxStream, err)
				}
				q = request()
				v.c.send(q)
				answer, end = v.c.answerOf(q.RequestID)
				result := resultOf(t, "the read after every candidate through the tail left", q.RequestID, answer)
				if result.BoundEnded || result.TailSeq != 0 || result.LastFrameSeq != 0 || len(v.c.framesOf(q.RequestID, end)) != 0 || result.Gap == nil || result.Gap.Kind != native.GapKindRetention || result.Gap.FirstSeq != tail+1 {
					t.Errorf("the read after every candidate through tail %d left was answered %s; want a completed read with no frame and the watermark's retention gap", tail, encoded(answer))
				}
			})
		}
	}
}

// A mailbox's newest item that one read answers "no message" for and the second read finds (R1): the
// read goes on to every copy through its captured tail, and envoy_catchup_read_misses_total counts
// the healed miss of reader mailbox once. An item that the second read finds above the captured tail
// may have been stored between the two reads, so the read counts nothing for it.
func TestAReaderWhoseNewestItemMissesOnceCountsItHealedUpToItsTail(t *testing.T) {
	for _, mergedRead := range []bool{false, true} {
		for _, late := range []bool{false, true} {
			name, want := "own", linkMisses{healed: 1}
			if mergedRead {
				name = "merged"
			}
			if late {
				name, want = name+"/an item stored after the capture", linkMisses{}
			}
			t.Run(name, func(t *testing.T) {
				var v *viewCase
				var cid string
				var store, miss atomic.Bool
				var stored atomic.Uint64
				v = newViewCase(t, replicaConfig{hooks: catchup.Hooks{Captured: func(context.Context, listenerwire.CatchupQueuedRequest, uint64) {
					if store.Swap(false) {
						stored.Store(v.copyIn(cid, catchuptest.SessionCopy{SourceSeq: v.cut + 1}))
					}
				}}})
				cid = v.n
				filter, err := native.SessionMailboxSubject(rigSession, v.n)
				if err != nil {
					t.Fatal(err)
				}
				if mergedRead {
					cid, filter = v.x, native.SessionMailboxPrefix+rigSession+".*"
				}
				var copies []uint64
				for range 2 {
					copies = append(copies, v.copyIn(cid, catchuptest.SessionCopy{SourceSeq: v.cut + 1}))
				}
				t.Cleanup(catchup.AnswerStoreReadsForTest(v.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if read.Stream == native.MailboxStream && read.Subject == filter && read.Seq == 0 && miss.Swap(false) {
						return bus.SubjectMessage{}, bus.ErrNoMessage
					}
					return leader()
				}))
				before := mailboxMisses(t, v.a.service)
				store.Store(late)
				miss.Store(true)
				request := own(newRequestID(), 0)
				if mergedRead {
					request = merged(newRequestID(), v.identity, 0)
				}
				v.c.send(request)
				answer, end := v.c.answerOf(request.RequestID)
				resultOf(t, "the read whose newest item missed once", request.RequestID, answer)
				var served []uint64
				for _, d := range v.c.framesOf(request.RequestID, end) {
					served = append(served, d.frame.Sequence)
				}
				if miss.Load() || late && stored.Load() == 0 {
					t.Fatalf("control: the newest item's read missed %t, and the item after the capture is at %d", !miss.Load(), stored.Load())
				}
				if !slices.Equal(served, copies) {
					t.Errorf("the read whose newest item missed once served %v, want the copies %v through its tail", served, copies)
				}
				requireMisses(t, "the read whose newest item missed once", v.a.service, before, want)
			})
		}
	}
}

func TestAReaderRequiresAnAnchoredCompleteIndexAfterItsTailDisappears(t *testing.T) {
	for _, mergedRead := range []bool{false, true} {
		name := "own"
		if mergedRead {
			name = "merged"
		}
		t.Run(name, func(t *testing.T) {
			var fault atomic.Int32
			var statuses atomic.Uint64
			v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{EvidenceStatus: func(_ context.Context, filter string, status bus.StreamStatus) (bus.StreamStatus, error) {
				if !strings.HasPrefix(filter, native.SessionMailboxPrefix) {
					return status, nil
				}
				statuses.Add(1)
				switch fault.Load() {
				case 1:
					status.LastSequence = 0
				case 2:
					status.ID = "another-mailbox-identity"
				case 3:
					status.Subjects = nil
				case 4:
					return status, errors.New("the filtered index is incomplete")
				}
				return status, nil
			}}})
			v.r.writer.RoleCopy(catchuptest.CopyProject, "reviewer", 0)
			tail := v.own()
			stream, err := v.r.js.Stream(testnats.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(native.SessionMailboxPrefix+">")); err != nil {
				t.Fatal(err)
			}
			request := func() listenerwire.CatchupCatchupRequest {
				id := newRequestID()
				if mergedRead {
					return merged(id, v.identity, 0)
				}
				return own(id, 0)
			}
			for i, what := range []string{"index below tail", "another identity", "missing index", "incomplete index"} {
				fault.Store(int32(i + 1))
				before := statuses.Load()
				q := request()
				v.c.send(q)
				answer, end := v.c.answerOf(q.RequestID)
				refusedUnavailable(t, what, q.RequestID, answer)
				if len(v.c.framesOf(q.RequestID, end)) != 0 || statuses.Load() == before {
					t.Fatalf("%s: no status was read or a frame was sent", what)
				}
				v.r.idle(v.n)
			}
			fault.Store(0)
			q := request()
			v.c.send(q)
			answer, end := v.c.answerOf(q.RequestID)
			result := resultOf(t, "the complete index under its captured identity", q.RequestID, answer)
			if result.BoundEnded || result.TailSeq != 0 || result.LastFrameSeq != 0 || len(v.c.framesOf(q.RequestID, end)) != 0 {
				t.Fatalf("the anchored empty index was answered %s; want mailbox tail 0 below stream tail %d with no frame", encoded(answer), tail)
			}
		})
	}
}

// A read whose newest item leaves ENVOY_MAILBOXES before the reader's consumer delivers it sends the
// items before it and ends at its bound. The read's first pull waits until no member holds the item
// (gone), since the consumer reads the store of the member it is placed on. A consumer that still
// counts the item leaves the pull open until nats.go ends it after a second, which the bound outlasts.
func TestAReaderWhoseNewestItemExpiresBeforeDeliveryAnswersBoundEnded(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=4s"}})
	cid := r.ownContext()
	copy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	newest := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: newContext()})
	stream, err := r.js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	reading, removed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(removed) })
	defer release()
	var first sync.Once
	restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		first.Do(func() {
			close(reading)
			<-removed
		})
		return consumer()
	})
	defer restore()
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	testwait.Receive(t, "the reader's first pull", reading)
	if err := stream.DeleteMsg(testnats.Context(t), newest); err != nil {
		t.Fatal(err)
	}
	r.gone(newest)
	release()
	answer, end := c.answerOf(id)
	result := resultOf(t, "the read whose completion witness disappeared", id, answer)
	frames := c.framesOf(id, end)
	if !result.BoundEnded || result.TailSeq != newest || result.LastFrameSeq != copy || len(frames) != 1 || frames[0].frame.Sequence != copy {
		t.Errorf("the read whose newest item %d disappeared was answered %s with %d frames; want copy %d and bound_ended below mailbox tail %d, not unrelated stream tail %d", newest, encoded(answer), len(frames), copy, newest, tail)
	}
}

func TestAStoredReadsSinceWhoseReadAnswersNoMessageIsUnavailable(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	first := rc.r.writer.Notification(alphaTopic, []byte(`{"first":1}`))
	last := rc.r.writer.Notification(alphaTopic, []byte(`{"last":1}`))
	search := max(rc.r.streamInfo(bus.Stream).State.FirstSeq, 1)
	search += (last - search) / 2
	for _, seq := range []uint64{0, search} {
		var misses atomic.Uint64
		restore := catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == bus.Stream && read.Subject == alphaTopic && read.Seq == seq {
				misses.Add(1)
				return bus.SubjectMessage{}, bus.ErrNoMessage
			}
			return leader()
		})
		answer := c.storedRead(readSince(alphaTopic, rc.storedAt(first), 10))
		restore()
		want := unavailableRead()
		if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != want.Code || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != *want.RetryAfterMs {
			t.Errorf("since read missing sequence %d was answered %s; want unavailable with a one-second retry and no advanced cursor", seq, encoded(answer))
		}
		if misses.Load() == 0 {
			t.Fatalf("the since read never met the missing answer at %d", seq)
		}
		page := pageOf(t, "the retry from the same since", c.storedRead(readSince(alphaTopic, rc.storedAt(first), 10)))
		if !slices.Equal(seqsOf(page), []uint64{first, last}) || page.NextSeq != last || page.StreamID != rc.identity || page.Gap != nil {
			t.Errorf("the retry read %+v; want both retained items %d and %d without a gap", page, first, last)
		}
	}
	stream, err := rc.r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(last)); err != nil {
		t.Fatal(err)
	}
	landSync(t, rc.r)
	var misses atomic.Uint64
	restore := catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == ">" && read.Seq == last {
			misses.Add(1)
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	})
	answer := c.storedRead(readSince(alphaTopic, rc.storedAt(last), 10))
	restore()
	readRefused(t, "the since read whose first-message probe answers no message", answer.Refusal, unavailableRead())
	if answer.Result != nil || misses.Load() == 0 {
		t.Errorf("the missing first-message probe answered %s after %d misses", encoded(answer), misses.Load())
	}
	page := pageOf(t, "the retry after the first-message probe recovers", c.storedRead(readSince(alphaTopic, rc.storedAt(last), 10)))
	if !slices.Equal(seqsOf(page), []uint64{last}) || page.Gap == nil || page.Gap.Kind != native.GapKindRetention {
		t.Errorf("the retry answered %+v; want the retained item %d with a retention gap", page, last)
	}
}
