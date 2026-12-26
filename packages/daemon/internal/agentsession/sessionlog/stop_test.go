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
