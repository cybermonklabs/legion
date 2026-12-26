package sessionlog

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBoundaryRefusesNewWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *PG, int64) event.Event
	}{
		{
			name: "turn_started",
			prepare: func(t *testing.T, _ *PG, _ int64) event.Event {
				return mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
			},
		},
		{
			name: "model_reply",
			prepare: func(t *testing.T, _ *PG, _ int64) event.Event {
				return mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			l := openLog(t, time.Minute)
			sid := newSession(t, l)
			epoch := acquire(t, l, sid, "driver")
			work := tc.prepare(t, l, epoch)
			stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-boundary"})
			mustAppend(t, l, sid, stop, AppendOpts{})
			before, err := l.Head(ctx, sid)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := l.Write(ctx, sid, epoch, work); !errors.Is(err, ErrStopping) || !errors.Is(err, ErrCancelled) {
				t.Fatalf("%s after stop: %v, want ErrStopping wrapping ErrCancelled", tc.name, err)
			}
			after, err := l.Head(ctx, sid)
			if err != nil || after.HeadSeq != before.HeadSeq {
				t.Fatalf("%s advanced the log from %d to %d: %v", tc.name, before.HeadSeq, after.HeadSeq, err)
			}
		})
	}
}

func TestManualCompactionOutcomesAnswerOnlyTheirRequest(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	first := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "compact-1"})
	seq, duplicate := mustAppend(t, l, sid, first, AppendOpts{})
	if duplicate {
		t.Fatal("the first request was a duplicate")
	}
	if got, dup := mustAppend(t, l, sid, first, AppendOpts{}); got != seq || !dup {
		t.Fatalf("retry: seq %d duplicate %v, want %d true", got, dup, seq)
	}
	next := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "compact-2"})
	if _, _, err := l.AppendInput(ctx, sid, testOwner, next, AppendOpts{}); !errors.Is(err, ErrCompactionBusy) {
		t.Fatalf("a distinct pending request: %v, want ErrCompactionBusy", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft}))
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver, event.CompactionFailed{}))
	if _, _, err := l.AppendInput(ctx, sid, testOwner, next, AppendOpts{}); !errors.Is(err, ErrCompactionBusy) {
		t.Fatalf("automatic outcomes consumed a manual request: %v", err)
	}
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	epoch = acquire(t, l, sid, "replacement-driver")
	head, err := l.Head(ctx, sid)
	if err != nil || !head.CompactPending || head.CompactSeq != seq {
		t.Fatalf("pending request after driver replacement: %+v, %v; want seq %d", head, err, seq)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver,
		event.CompactionFailed{RequestSeq: seq + 1})); !errors.Is(err, ErrWriter) {
		t.Fatalf("mismatched result: %v, want ErrWriter", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver,
		event.Checkpoint{Method: event.MethodSoft, RequestSeq: seq}))
	second, _ := mustAppend(t, l, sid, next, AppendOpts{})
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver,
		event.CompactionFailed{RequestSeq: seq})); !errors.Is(err, ErrWriter) {
		t.Fatalf("stale result: %v, want ErrWriter", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver,
		event.CompactionFailed{RequestSeq: second}))
	third := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "compact-3"})
	mustAppend(t, l, sid, third, AppendOpts{})
}
