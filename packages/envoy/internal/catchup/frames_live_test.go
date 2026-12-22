//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The frames of a catch-up request go only to the live subject derived from its request subject,
// and its answer alone to its stored reply subject: the replica publishes one frame for each copy
// on that live subject, on no other live subject, and once on the reply subject, the answer, which
// carries no frame header; another context of the session receives nothing.
func TestFramesGoOnlyToTheLiveSubjectOfTheRequest(t *testing.T) {
	r := newRig(t, rigConfig{})
	var mu sync.Mutex
	var reply string
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Answering: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
		mu.Lock()
		defer mu.Unlock()
		reply = request.ReplySubject
	}}})
	ctx := newContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	other := r.client(2, newContext())
	id := newRequestID()
	c.send(own(id, 0))
	answer, at := c.answerOf(id)
	resultOf(t, "the read", id, answer)
	if frames := c.framesOf(id, -1); len(frames) != len(copies) {
		t.Errorf("the client received %d frames on its live subject, want one for each of the %d copies", len(frames), len(copies))
	}
	if header := c.log.all()[at].msg.Header; header.Get(native.HeaderFrame) != "" || header.Get(native.HeaderNatsStream) != "" {
		t.Errorf("the answer carries frame headers %v", header)
	}
	mu.Lock()
	stored := reply
	mu.Unlock()
	live := 0
	for _, subject := range a.subjects(t) {
		switch {
		case subject == c.live:
			live++
		case strings.HasPrefix(subject, native.SessionLivePrefix):
			t.Errorf("the replica published on the live subject %s, not the request's %s", subject, c.live)
		case strings.HasPrefix(subject, "_R_.") || strings.HasPrefix(subject, "_INBOX"):
			if subject != stored {
				t.Errorf("the replica published on the reply subject %s, not the request's stored %s", subject, stored)
			}
		}
	}
	if live != len(copies) {
		t.Errorf("the replica published %d times on the request's live subject, want one frame for each of the %d copies", live, len(copies))
	}
	if n := a.count(t, stored); n != 1 {
		t.Errorf("the replica published %d times on the stored reply subject %s, want the answer alone", n, stored)
	}
	if log := other.log.all(); len(log) != 0 {
		t.Errorf("another context of the session received %d messages", len(log))
	}
}

// After a restore of ENVOY_MAILBOXES, recorded by a test-written recovery record that names the
// previous identity and restored_through, a catch-up read covers restored copies whose stored
// Envoy-Mailbox-Stream-Id names the old identity and copies written after the restore. The tail
// answer names the current identity and the record's restored_through, and every frame names the
// current identity, restored copies included; each frame carries Nats-Stream ENVOY_MAILBOXES, the
// copy's mailbox subject, sequence and stored time, Envoy-Frame catchup and the request id;
// Nats-Last-Sequence chains from the request's start cursor through each previous frame; and the
// answer names the current identity and the last frame.
func TestCatchupFramesAfterARestoreNameTheCurrentIdentity(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := newContext()
	r.register(rigSession, ctx)
	mailbox, err := native.SessionMailboxSubject(rigSession, ctx)
	if err != nil {
		t.Fatalf("the mailbox: %v", err)
	}
	old := r.writer.MailboxIdentity()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	const restored = "restored-identity"
	r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-restore", PreviousStreamID: old, StreamID: restored, RestoredThrough: copies[1]})
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	if tail := c.tail(); tail.MailboxStreamID != restored || tail.RestoredThrough == nil || *tail.RestoredThrough != copies[1] {
		t.Errorf("the tail answer names the identity %q and restored_through %s, want the restored stream's %q and the recovery record's %d",
			tail.MailboxStreamID, sequenceOrNone(tail.RestoredThrough), restored, copies[1])
	}
	got := c.catchUp(0)
	if len(got.attempts) != 1 {
		t.Fatalf("the read took %d attempts, want one", len(got.attempts))
	}
	if !slices.Equal(got.handled, copies) {
		t.Errorf("the read handled %v, want the restored and later copies %v", got.handled, copies)
	}
	last := uint64(0)
	for _, f := range c.framesOf(got.attempts[0], -1) {
		frame, header := f.frame, f.msg.Header
		if frame.MailboxStreamID != restored {
			t.Errorf("the frame of %d names the identity %q (the copy was stored under %q), want the current %q", frame.Sequence, frame.MailboxStreamID, old, restored)
		}
		stamp, err := native.FormatNatsTimeStamp(r.storedAt(frame.Sequence))
		if err != nil {
			t.Fatalf("the stored time of %d: %v", frame.Sequence, err)
		}
		if header.Get(native.HeaderNatsStream) != native.MailboxStream || frame.Subject != mailbox || header.Get(native.HeaderNatsTimeStamp) != stamp ||
			frame.Kind != native.FrameKindCatchup || header.Get(native.HeaderFrame) != native.FrameKindCatchup || frame.CatchupRequestID != got.attempts[0] {
			t.Errorf("the frame of %d carries %v, want Nats-Stream %s, Nats-Subject %s, Nats-Time-Stamp %s, Envoy-Frame catchup and the request id %s", frame.Sequence, header, native.MailboxStream, mailbox, stamp, got.attempts[0])
		}
		if frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want %d", frame.Sequence, frame.LastSequence, last)
		}
		last = frame.Sequence
	}
	if got.result.MailboxStreamID != restored || got.result.LastFrameSeq != copies[len(copies)-1] {
		t.Errorf("the answer names the identity %q and the last frame %d, want %q and %d", got.result.MailboxStreamID, got.result.LastFrameSeq, restored, copies[len(copies)-1])
	}
}

// sequenceOrNone is the sequence seq names, or "none" where it names none.
func sequenceOrNone(seq *uint64) string {
	if seq == nil {
		return "none"
	}
	return strconv.FormatUint(*seq, 10)
}

// Every frame of a catch-up read decodes with the contracts' frame decoder as a catch-up frame of
// the request: a data copy as a copy with its own digest, origin and source, fan-out's registration
// and rebuild markers as markers, and a stream_replaced gap marker as a gap, each with the stored
// body.
func TestEveryCatchupFrameDecodesWithTheContractsDecoder(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := newContext()
	type stored struct {
		seq  uint64
		item string
		data []byte
	}
	var items []stored
	add := func(seq uint64, item string, data []byte) { items = append(items, stored{seq, item, data}) }
	add(r.writer.Marker(rigSession, ctx, native.MarkerRegistration, "", ""), native.ItemTypeMarker, nil)
	body := []byte(`{"copy":"first"}`)
	add(r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, Data: body}), native.ItemTypeCopy, body)
	add(r.writer.Marker(rigSession, ctx, native.MarkerGap, native.GapKindStreamReplaced, ""), native.ItemTypeGap, nil)
	add(r.writer.Marker(rigSession, ctx, native.MarkerRebuildComplete, "", ""), native.ItemTypeMarker, nil)
	c := r.client(1, ctx)
	got := c.catchUp(0)
	frames := c.framesOf(got.attempts[len(got.attempts)-1], -1)
	if len(frames) != len(items) {
		t.Fatalf("the read sent %d frames, want one for each of the %d stored items", len(frames), len(items))
	}
	for i, f := range frames {
		want := items[i]
		frame := f.frame
		if f.err != nil || frame.Kind != native.FrameKindCatchup || frame.Mailbox != native.MailboxKindSession || frame.Sequence != want.seq || frame.Item.Type != want.item {
			t.Errorf("frame %d decodes as %+v (%v), want a catch-up frame of the session mailbox item %d of type %s", i, frame, f.err, want.seq, want.item)
		}
		if want.item == native.ItemTypeCopy && (frame.Item.Copy == nil || frame.Item.Copy.PublicationDigest == "" || frame.Item.Copy.SourceSeq == nil) {
			t.Errorf("the copy's frame carries the item %+v, want its digest and source", frame.Item)
		}
		if want.item == native.ItemTypeGap && (frame.Item.Gap == nil || frame.Item.Gap.Kind != native.GapKindStreamReplaced) {
			t.Errorf("the gap marker's frame carries the item %+v, want a stream_replaced gap", frame.Item)
		}
		if !bytes.Equal(f.msg.Data, want.data) {
			t.Errorf("the frame of %d carries the body %q, want the stored %q", want.seq, f.msg.Data, want.data)
		}
	}
}

// A read's frames chain from its start cursor: the first frame's Nats-Last-Sequence is the cursor
// the request names, each later one the previous frame's sequence, and the answer names the last
// frame's sequence; a read with nothing after its cursor sends no frame, and its answer names the
// cursor.
func TestTheAnswerNamesTheLastFramesSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := newContext()
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	id := newRequestID()
	c.send(own(id, copies[0]))
	answer, at := c.answerOf(id)
	result := resultOf(t, "a read from the first copy", id, answer)
	last := copies[0]
	var seqs []uint64
	for _, f := range c.framesOf(id, at) {
		if f.frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want %d", f.frame.Sequence, f.frame.LastSequence, last)
		}
		last = f.frame.Sequence
		seqs = append(seqs, last)
	}
	if !slices.Equal(seqs, copies[1:]) || result.LastFrameSeq != copies[2] {
		t.Errorf("the read from %d sent %v and named the last frame %d, want %v and %d", copies[0], seqs, result.LastFrameSeq, copies[1:], copies[2])
	}
	testwait.Until(t, "the first read to leave the queue", func() (uint64, bool) {
		msgs := r.requests().State.Msgs
		return msgs, msgs == 0
	})
	current := newRequestID()
	c.send(own(current, copies[2]))
	answer, _ = c.answerOf(current)
	result = resultOf(t, "a read from the last copy", current, answer)
	if frames := c.framesOf(current, -1); len(frames) != 0 || result.LastFrameSeq != copies[2] {
		t.Errorf("the read from the last copy sent %d frames and named the last frame %d, want none and its cursor %d", len(frames), result.LastFrameSeq, copies[2])
	}
}

// A merged read's frames chain from its start cursor through each frame it sent, across the
// session's mailboxes: the first frame's Nats-Last-Sequence is the read_seq the request names, each
// later one the previous frame's sequence, whichever mailbox either is in and whatever excluded copy
// lies between them, never the copy's predecessor on its own mailbox subject; each frame is a
// catch-up frame of the request under the current identity; and the answer names the last frame's
// sequence.
func TestCatchupFramesChainFromTheStartCursorOnAMergedRead(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	start := v.own()
	want := []uint64{v.own(), v.direct(v.x)}
	v.excluded()
	want = append(want, v.own(), v.direct(v.x))
	id := newRequestID()
	v.c.send(merged(id, v.identity, start))
	answer, at := v.c.answerOf(id)
	result := resultOf(t, "the merged read", id, answer)
	last := start
	var sent []uint64
	for _, f := range v.c.framesOf(id, at) {
		frame := f.frame
		if frame.Kind != native.FrameKindCatchup || frame.CatchupRequestID != id || frame.MailboxStreamID != v.identity {
			t.Errorf("the frame of %d decodes as a %s frame of request %q under %q, want a catch-up frame of %s under %q", frame.Sequence, frame.Kind, frame.CatchupRequestID, frame.MailboxStreamID, id, v.identity)
		}
		if frame.LastSequence != last {
			t.Errorf("the frame of %d (%s) names the predecessor %d, want %d, the request's previous frame or its start cursor", frame.Sequence, frame.Subject, frame.LastSequence, last)
		}
		last = frame.Sequence
		sent = append(sent, last)
	}
	if !slices.Equal(sent, want) || result.LastFrameSeq != want[len(want)-1] {
		t.Errorf("the merged read from %d sent %v and named the last frame %d, want %v and %d", start, sent, result.LastFrameSeq, want, want[len(want)-1])
	}
}
