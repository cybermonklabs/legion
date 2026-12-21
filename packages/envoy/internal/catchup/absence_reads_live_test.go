//go:build natslive

package catchup_test

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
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
			a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=3s"}})
			cid := newContext()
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
			if !slices.Equal(got, copies) || result.LastFrameSeq != copies[len(copies)-1] || result.TailSeq != tail || result.BoundEnded {
				t.Errorf("stale pending zero: frames %v, answer %s; want copies %v, tail %d, and a completed read without the unrelated tail's frame", got, encoded(answer), copies, tail)
			}
			if !stale.Load() {
				t.Fatal("the reader never met the stale pending answer")
			}
		})
	}
}

func TestAReaderWhosePendingStaysZeroAnswersBoundEnded(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=1s"}})
	cid := newContext()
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

func TestAReaderWithNoMatchingCopyEndsAtAnUnrelatedTailWithoutAFrame(t *testing.T) {
	v := newViewCase(t, replicaConfig{env: []string{catchup.ReadBoundSetting + "=1s"}})
	tail := v.r.writer.Marker("ses_tail_witness", newContext(), native.MarkerRebuildComplete, "", "")
	for _, request := range []listenerwire.CatchupCatchupRequest{own(newRequestID(), 0), merged(newRequestID(), v.identity, 0)} {
		v.c.send(request)
		answer, end := v.c.answerOf(request.RequestID)
		result := resultOf(t, "the read of an empty view", request.RequestID, answer)
		if result.BoundEnded || result.TailSeq != tail || result.LastFrameSeq != 0 || len(v.c.framesOf(request.RequestID, end)) != 0 {
			t.Errorf("an empty view was answered %s; want completed through %d without a frame of the unrelated subject", encoded(answer), tail)
		}
		v.r.idle(v.n)
	}
}

func TestAReaderWhoseTailAnswersNoMessageIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := newContext()
	for range 2 {
		r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	}
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: newContext()})
	var misses atomic.Uint64
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream && read.Subject == "" && read.Seq == tail {
			misses.Add(1)
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	})
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	restore()
	refusedUnavailable(t, "the read whose tail answered no message", id, answer)
	if frames := c.framesOf(id, end); len(frames) != 0 || misses.Load() == 0 {
		t.Errorf("the read whose tail answered no message sent %d frames after %d missing reads; want none after at least one", len(frames), misses.Load())
	}
	r.idle(cid)
	stream, err := r.js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	if err := stream.Purge(testnats.Context(t)); err != nil {
		t.Fatalf("purge %s: %v", native.MailboxStream, err)
	}
	id = newRequestID()
	c.send(own(id, 0))
	answer, end = c.answerOf(id)
	result := resultOf(t, "the read after every copy through the tail left", id, answer)
	if result.BoundEnded || result.TailSeq != tail || result.LastFrameSeq != 0 || len(c.framesOf(id, end)) != 0 {
		t.Errorf("the read after every copy through tail %d left was answered %s; want a completed read with no frame", tail, encoded(answer))
	}
}

func TestAReaderWhoseTailExpiresBeforeDeliveryAnswersBoundEnded(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.ReadBoundSetting + "=1s"}})
	cid := newContext()
	copy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	tail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: newContext()})
	stream, err := r.js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	var removed atomic.Bool
	restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		if removed.CompareAndSwap(false, true) {
			if err := stream.DeleteMsg(testnats.Context(t), tail); err != nil {
				return nil, 0, err
			}
		}
		return consumer()
	})
	defer restore()
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	result := resultOf(t, "the read whose completion witness disappeared", id, answer)
	frames := c.framesOf(id, end)
	if !result.BoundEnded || result.TailSeq != tail || result.LastFrameSeq != copy || len(frames) != 1 || frames[0].frame.Sequence != copy || !removed.Load() {
		t.Errorf("the read whose witness disappeared was answered %s with %d frames; want copy %d and bound_ended below %d", encoded(answer), len(frames), copy, tail)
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
