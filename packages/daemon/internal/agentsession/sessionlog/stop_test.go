package sessionlog

import (
	"errors"
	"slices"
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

func TestModelChargeIsDurableExactlyOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	charge := func(turn int, attempt string) event.Event {
		return mustEvent(t, event.KindModelCharge, event.AuthorDriver, event.ModelCharge{
			Turn: turn, Step: 1, AttemptID: attempt, Usage: event.Usage{Input: 9, CostUSD: 0.25, Metered: true},
		})
	}
	if _, err := l.Write(ctx, sid, epoch, charge(1, "before-stop")); !errors.Is(err, ErrWriter) {
		t.Fatalf("charge without a stop or hold: %v, want ErrWriter", err)
	}
	stop := mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-charge"})
	mustAppend(t, l, sid, stop, AppendOpts{})
	if _, err := l.Write(ctx, sid, epoch, charge(2, "wrong-turn")); !errors.Is(err, ErrWriter) {
		t.Fatalf("charge for a different turn: %v, want ErrWriter", err)
	}
	if _, err := l.Write(ctx, sid, epoch, charge(1, "")); !errors.Is(err, ErrWriter) {
		t.Fatalf("charge with no attempt identity: %v, want ErrWriter", err)
	}
	seq := mustWrite(t, l, sid, epoch, charge(1, "attempt-1"))[0]
	if _, err := l.Write(ctx, sid, epoch-1, charge(1, "attempt-1")); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale writer's charge: %v, want ErrFenced", err)
	}
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	epoch = acquire(t, l, sid, "replacement")
	if again := mustWrite(t, l, sid, epoch, charge(1, "attempt-1"))[0]; again != seq {
		t.Fatalf("retry after takeover: seq %d, want existing seq %d", again, seq)
	}
	evs, err := l.Range(ctx, sid, seq, seq)
	if err != nil || len(evs) != 1 {
		t.Fatalf("stored charge: %v, %v", evs, err)
	}
	body, err := event.Decode[event.ModelCharge](evs[0].Body)
	if err != nil || body.AttemptID != "attempt-1" || body.Usage.CostUSD != 0.25 {
		t.Fatalf("stored charge decoded as %+v, %v", body, err)
	}
	winner, err := l.ModelAttempt(ctx, sid, 1, "attempt-1")
	if err != nil || winner.Seq != seq || winner.Kind != event.KindModelCharge {
		t.Fatalf("read the winning attempt: %+v, %v; want charge at %d", winner, err, seq)
	}
	changedCharge := mustEvent(t, event.KindModelCharge, event.AuthorDriver, event.ModelCharge{
		Turn: 1, Step: 1, AttemptID: "attempt-1", Usage: event.Usage{Input: 8, CostUSD: 0.2, Metered: true},
	})
	if _, err := l.Write(ctx, sid, epoch, changedCharge); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("different usage for a committed attempt: %v, want ErrAttemptConflict", err)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindModelReply, event.AuthorDriver,
		event.ModelReply{Turn: 1, Step: 1, AttemptID: "attempt-1"})); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("a reply for an already charged attempt: %v, want ErrAttemptConflict", err)
	}

	other := newSession(t, l)
	otherEpoch := acquire(t, l, other, "driver")
	mustWrite(t, l, other, otherEpoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	mustWrite(t, l, other, otherEpoch, mustEvent(t, event.KindModelReply, event.AuthorDriver,
		event.ModelReply{Turn: 1, Step: 1, AttemptID: "already-replied"}))
	mustAppend(t, l, other, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-after-reply"}), AppendOpts{})
	if _, err := l.Write(ctx, other, otherEpoch, charge(1, "already-replied")); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("charge for an already committed reply: %v, want ErrAttemptConflict", err)
	}
}

func TestReplyPlanRetryAfterStop(t *testing.T) {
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
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, RequestSeq: head.HeadSeq, AttemptID: "lost-ack", Usage: event.Usage{Input: 2, Metered: true},
	})
	plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: "batch-call", Name: "bash", Placement: event.PlacementExecutor,
	})
	original, err := l.Write(ctx, sid, epoch, reply, plan)
	if err != nil || len(original) != 2 {
		t.Fatalf("initial reply-plan batch: %v, %v", original, err)
	}
	mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-after-batch"}), AppendOpts{})
	before, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	retried, err := l.Write(ctx, sid, epoch, reply, plan)
	if err != nil || !slices.Equal(retried, original) {
		t.Fatalf("lost-ack retry after stop: %v, %v; want %v", retried, err, original)
	}
	changed := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: "batch-call", Name: "different-tool", Placement: event.PlacementExecutor,
	})
	if _, err := l.Write(ctx, sid, epoch, reply, changed); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("retry with a different plan: %v, want ErrAttemptConflict", err)
	}
	if _, err := l.Write(ctx, sid, epoch, reply); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("retry missing its plan: %v, want ErrAttemptConflict", err)
	}
	extra := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: "extra", Name: "bash", Placement: event.PlacementExecutor,
	})
	if _, err := l.Write(ctx, sid, epoch, reply, plan, extra); !errors.Is(err, ErrAttemptConflict) {
		t.Fatalf("retry with an extra plan: %v, want ErrAttemptConflict", err)
	}
	after, err := l.Head(ctx, sid)
	if err != nil || after.HeadSeq != before.HeadSeq {
		t.Fatalf("retry changed head from %d to %d: %v", before.HeadSeq, after.HeadSeq, err)
	}
}
