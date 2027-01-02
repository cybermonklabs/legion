package sessionlog

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWriteFramedIsAtomic(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	frames := [][]byte{{0, 1, 2}, {3, 0}, {4, 5, 0xff}}
	cp := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: "snapcompact", Frames: len(frames)})
	seq, err := l.WriteFramed(ctx, sid, epoch, cp, frames)
	if err != nil || seq != 1 {
		t.Fatalf("append framed checkpoint: seq %d, err %v", seq, err)
	}
	if got, err := l.Frames(ctx, sid, seq); err != nil || !reflect.DeepEqual(got, frames) {
		t.Fatalf("read checkpoint frames: %v, %v; want %v", got, err, frames)
	}
	assertEmpty := func(wantHead int64) {
		t.Helper()
		snap, err := l.Load(ctx, sid)
		if err != nil || snap.Head.HeadSeq != wantHead || snap.Head.CheckpointSeq != wantHead {
			t.Fatalf("head after refused write: head %d, checkpoint %d, err %v; want %d", snap.Head.HeadSeq, snap.Head.CheckpointSeq, err, wantHead)
		}
		if got, err := l.Frames(ctx, sid, wantHead+1); err != nil || len(got) != 0 {
			t.Fatalf("frames left by refused write: %v, %v", got, err)
		}
	}
	// A NULL frame fails the insert after the event and earlier frames have been written.
	if seq, err := l.WriteFramed(ctx, sid, epoch, cp, [][]byte{frames[0], nil, frames[2]}); err == nil || seq != 0 {
		t.Fatalf("writing a NULL frame: seq %d, err %v; want failure with no seq", seq, err)
	}
	assertEmpty(1)
	if seq, err := l.WriteFramed(ctx, sid, epoch, cp, nil); !errors.Is(err, ErrWriter) || seq != 0 {
		t.Fatalf("writing a checkpoint without its advertised frames: seq %d, err %v; want ErrWriter", seq, err)
	}
	assertEmpty(1)
	if seqs, err := l.Write(ctx, sid, epoch, cp); !errors.Is(err, ErrWriter) || len(seqs) != 0 {
		t.Fatalf("plain Write accepted a checkpoint with frame references: seqs %v, err %v; want ErrWriter", seqs, err)
	}
	assertEmpty(1)
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	acquire(t, l, sid, "next driver")
	if seq, err := l.WriteFramed(ctx, sid, epoch, cp, frames); !errors.Is(err, ErrFenced) || seq != 0 {
		t.Fatalf("write under stale epoch: seq %d, err %v; want ErrFenced", seq, err)
	}
	assertEmpty(1)
}

func TestFramedResultCommitsIndexAndCompactionAnswerTogether(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindCompactRequested, event.AuthorGateway,
		event.CompactRequested{DeliveryID: "compact"}), AppendOpts{})
	cp := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: "snapcompact", CoversToSeq: request, RequestSeq: request, Frames: 1,
	})
	if seq, err := l.WriteFramed(ctx, sid, epoch, cp, [][]byte{nil}); err == nil || seq != 0 {
		t.Fatalf("invalid framed result: seq %d, err %v, want no commit", seq, err)
	}
	if h := forkHead(t, l, sid); h.HeadSeq != request || h.CheckpointSeq != 0 || !h.CompactPending {
		t.Fatalf("invalid framed result changed head: %+v", h)
	}
	if refs, err := l.Checkpoints(ctx, sid); err != nil || len(refs) != 0 {
		t.Fatalf("invalid framed result left index rows: %v, %v", refs, err)
	}
	seq, err := l.WriteFramed(ctx, sid, epoch, cp, [][]byte{{1}})
	if err != nil || seq != request+1 {
		t.Fatalf("framed result: seq %d, err %v, want %d", seq, err, request+1)
	}
	if h := forkHead(t, l, sid); h.HeadSeq != seq || h.CheckpointSeq != seq || h.CompactPending {
		t.Fatalf("framed result did not answer compaction: %+v", h)
	}
	if refs, err := l.Checkpoints(ctx, sid); err != nil || len(refs) != 1 || refs[0].Seq != seq || refs[0].CoversTo != request {
		t.Fatalf("framed result index: %v, %v, want only seq %d covering %d", refs, err, seq, request)
	}
}

func TestNewest(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	for i := 1; i <= 14; i++ {
		var ev event.Event
		switch i {
		case 5, 9, 14:
			ev = mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: fmt.Sprintf("revision %d", i)})
		default:
			ev = mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodShake})
		}
		mustWrite(t, l, sid, epoch, ev)
	}
	for _, tc := range []struct{ through, want int64 }{{4, 0}, {9, 9}, {10, 9}, {14, 14}} {
		got, ok, err := l.Newest(ctx, sid, event.KindDocRevision, tc.through)
		if err != nil || ok != (tc.want != 0) || got.Seq != tc.want {
			t.Fatalf("Newest through %d: seq %d, found %v, err %v; want seq %d", tc.through, got.Seq, ok, err, tc.want)
		}
		if ok {
			doc, err := event.Decode[event.DocRevision](got.Body)
			if err != nil || doc.Text != fmt.Sprintf("revision %d", tc.want) || got.Session != sid || got.Epoch != epoch {
				t.Fatalf("Newest through %d: event %+v, doc %+v, err %v", tc.through, got, doc, err)
			}
		}
	}
}
