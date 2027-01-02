package natscallout

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
)

type turn struct {
	deciding, committing chan struct{}
	in                   chan struct{}
	ends                 time.Time
}

type turnKey struct{}

func (t *turn) take(ctx context.Context, place chan struct{}) error {
	if t.in == place {
		return nil
	}
	select {
	case place <- struct{}{}:
		t.leave()
		t.in = place
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *turn) leave() {
	if t.in != nil {
		<-t.in
		t.in = nil
	}
}

type questions struct {
	*turn
	clock clock.Clock
	limit time.Duration
}

func askTheLoginsDatabase(ctx context.Context, clk clock.Clock, limit, keep time.Duration) (context.Context, context.CancelFunc) {
	turn, _ := ctx.Value(turnKey{}).(*turn)
	longest := limit
	if turn != nil {
		longest = max(limit, turn.ends.Sub(clk.Now())-keep)
	}
	ctx, cancel := clk.WithTimeout(ctx, longest)
	return logindb.WithPlace(ctx, questions{turn, clk, limit}), cancel
}

func (q questions) Ask(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if q.turn != nil {
		if err := q.take(ctx, q.deciding); err != nil {
			return nil, nil, err
		}
	}
	ctx, cancel := q.clock.WithTimeout(ctx, q.limit)
	return ctx, cancel, nil
}

func (q questions) Wait(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if q.turn == nil || q.in == q.committing {
		return ctx, func() {}, nil
	}
	select {
	case q.committing <- struct{}{}:
		q.leave()
		q.in = q.committing
		return ctx, func() {}, nil
	default:
		return q.Ask(ctx)
	}
}
