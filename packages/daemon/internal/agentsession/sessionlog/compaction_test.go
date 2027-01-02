package sessionlog

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAutomaticCompactionAnswersItsReservation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	window := AutomaticWindow{HeadSeq: head.HeadSeq, CoversToSeq: head.HeadSeq,
		Methods: []event.Method{event.MethodShake, event.MethodSoft}, Digest: "sha256:window"}

	taken, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, window)
	if err != nil || taken.ID == uuid.Nil || taken.Epoch != epoch || !taken.Window.Same(window) {
		t.Fatalf("reserve: %+v, %v", taken, err)
	}
	again, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, window)
	if err != nil || !again.Same(taken) {
		t.Fatalf("a repeat of the same window took %+v, %v; want %+v", again, err, taken)
	}
	reordered := window
	reordered.Methods = []event.Method{event.MethodSoft, event.MethodShake}
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, reordered); !errors.Is(err, ErrCompactionBusy) {
		t.Fatalf("a changed fallback order: %v, want ErrCompactionBusy", err)
	}
	other := window
	other.Digest = "sha256:another"
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, other); !errors.Is(err, ErrCompactionBusy) {
		t.Fatalf("a second window: %v, want ErrCompactionBusy", err)
	}
	held, err := l.Head(ctx, sid)
	if err != nil || held.AutomaticCompaction == nil || !held.AutomaticCompaction.Same(taken) {
		t.Fatalf("head holds %+v, %v; want %+v", held.AutomaticCompaction, err, taken)
	}

	checkpoint := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: window.Methods[0], CoversToSeq: window.CoversToSeq})
	if _, err := l.CommitAutomaticCompaction(ctx, sid, epoch, uuid.New(), checkpoint); !errors.Is(err, ErrStaleCompaction) {
		t.Fatalf("another reservation's outcome: %v, want ErrStaleCompaction", err)
	}
	seq, err := l.CommitAutomaticCompaction(ctx, sid, epoch, taken.ID, checkpoint)
	if err != nil || seq <= head.HeadSeq {
		t.Fatalf("commit: %d, %v", seq, err)
	}
	repeat, err := l.CommitAutomaticCompaction(ctx, sid, epoch, taken.ID, checkpoint)
	if err != nil || repeat != seq {
		t.Fatalf("a repeat of the committed outcome: %d, %v; want %d written once", repeat, err, seq)
	}
	settled, err := l.Head(ctx, sid)
	if err != nil || settled.AutomaticCompaction != nil || settled.HeadSeq != seq {
		t.Fatalf("after the outcome the head is %+v at %d, %v; want no reservation at %d", settled.AutomaticCompaction, settled.HeadSeq, err, seq)
	}
}

func TestAutomaticReservationNeedsAFreshHead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	window := AutomaticWindow{HeadSeq: head.HeadSeq, CoversToSeq: head.HeadSeq,
		Methods: []event.Method{event.MethodShake}, Digest: "sha256:window"}
	mustAppend(t, l, sid, input(t, "between", false, "arrived after the capture"), AppendOpts{})
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, window); !errors.Is(err, ErrRecapture) {
		t.Fatalf("a window captured before an append: %v, want ErrRecapture", err)
	}
	stale, err := l.Head(ctx, sid)
	if err != nil || stale.AutomaticCompaction != nil {
		t.Fatalf("the refused reservation left %+v, %v; want none", stale.AutomaticCompaction, err)
	}
	window.HeadSeq, window.CoversToSeq = stale.HeadSeq, stale.HeadSeq
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, epoch, window); err != nil {
		t.Fatalf("a window captured after the append: %v", err)
	}
}

func TestAutomaticReservationIsRetiredOnTakeover(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	first := acquire(t, l, sid, "driver-1")
	mustWrite(t, l, sid, first, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	window := AutomaticWindow{HeadSeq: head.HeadSeq, CoversToSeq: head.HeadSeq,
		Methods: []event.Method{event.MethodShake}, Digest: "sha256:window"}
	abandoned, err := l.ReserveAutomaticCompaction(ctx, sid, first, window)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(ctx, sid, first); err != nil {
		t.Fatal(err)
	}
	before, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}

	second := acquire(t, l, sid, "driver-2")
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, second, window); !errors.Is(err, ErrRecapture) {
		t.Fatalf("a takeover reusing the abandoned worker's snapshot: %v, want ErrRecapture", err)
	}
	after, err := l.Head(ctx, sid)
	if err != nil || after.HeadSeq != before.HeadSeq+1 || after.AutomaticCompaction != nil {
		t.Fatalf("the takeover left the head at %d with %+v, %v; want the interrupted record at %d and no reservation",
			after.HeadSeq, after.AutomaticCompaction, err, before.HeadSeq+1)
	}
	retired := lastCompactionFailure(t, l, sid)
	if retired.Reason != event.ReasonInterrupted || retired.RequestSeq != 0 {
		t.Fatalf("the abandoned reservation was retired as %+v; want a sequence-zero %q", retired, event.ReasonInterrupted)
	}
	window.HeadSeq, window.CoversToSeq, window.Digest = after.HeadSeq, after.HeadSeq, "sha256:fresh"
	taken, err := l.ReserveAutomaticCompaction(ctx, sid, second, window)
	if err != nil || taken.ID == abandoned.ID || taken.Epoch != second {
		t.Fatalf("the takeover's fresh reservation: %+v, %v; want a new one at epoch %d", taken, err, second)
	}
	if _, err := l.CommitAutomaticCompaction(ctx, sid, second, abandoned.ID, mustEvent(t, event.KindCheckpoint,
		event.AuthorDriver, event.Checkpoint{Method: window.Methods[0], CoversToSeq: window.CoversToSeq})); !errors.Is(err, ErrStaleCompaction) {
		t.Fatalf("the abandoned worker's outcome: %v, want ErrStaleCompaction", err)
	}

	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-automatic"})
	mustAppend(t, l, sid, stop, AppendOpts{})
	if err := l.Release(ctx, sid, second); err != nil {
		t.Fatal(err)
	}
	blocked, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	third := acquire(t, l, sid, "driver-3")
	window.HeadSeq, window.CoversToSeq = blocked.HeadSeq, blocked.HeadSeq
	if _, err := l.ReserveAutomaticCompaction(ctx, sid, third, window); !errors.Is(err, ErrStopping) {
		t.Fatalf("a takeover during a stop: %v, want ErrStopping", err)
	}
	stopped := lastCompactionFailure(t, l, sid)
	if stopped.Reason != event.ReasonStopping || stopped.RequestSeq != 0 {
		t.Fatalf("the blocked takeover retired the reservation as %+v; want a sequence-zero %q", stopped, event.ReasonStopping)
	}
	left, err := l.Head(ctx, sid)
	if err != nil || left.AutomaticCompaction != nil || left.HeadSeq != blocked.HeadSeq+1 {
		t.Fatalf("after the blocked takeover the head is %d with %+v, %v; want the stopping record at %d and no reservation",
			left.HeadSeq, left.AutomaticCompaction, err, blocked.HeadSeq+1)
	}
}

func lastCompactionFailure(t *testing.T, l *PG, sid uuid.UUID) event.CompactionFailed {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind != event.KindCompactionFailed {
			continue
		}
		body, err := event.Decode[event.CompactionFailed](evs[i].Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	t.Fatalf("the session holds no compaction_failed in %d events", len(evs))
	return event.CompactionFailed{}
}
