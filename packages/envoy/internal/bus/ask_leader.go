package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

const (
	leaderAskLimit = time.Second
	leaderAskPause = 50 * time.Millisecond
)

// ErrNoLeaderAnswered is the error of a read of a key for which a server that is not the stream's leader
// answered each question.
var ErrNoLeaderAnswered = errors.New("no server that leads the stream answered")

type leaderAsksKey struct{}

// LeaderAsks records, for the reads of one caller, whether one of them has used up its second of questions.
//
// A client takes the first answer to a request. A server whose copy of a stream had a write error stays in
// the stream's group, knows no leader and answers at once, until it is restarted. So a read whose first
// answer is not the leader's is asked again, for up to a second. That reaches the leader from a client whose
// server is not nearer to the broken one than to the leader. From there, and from the broken server itself,
// the broken one answers first each time. Once one read of the caller has used up its second, the later ones
// take the first answer. A read that reaches the leader after a few questions adds its own short wait.
type LeaderAsks struct{ unanswered atomic.Bool }

func (a *LeaderAsks) Share(ctx context.Context) context.Context {
	return context.WithValue(ctx, leaderAsksKey{}, a)
}

// ShareLeaderAsks is ctx for a caller whose reads take the first answer once one of them has used up its second
// (LeaderAsks). It is ctx itself where that holds already.
func ShareLeaderAsks(ctx context.Context) context.Context {
	if _, shared := ctx.Value(leaderAsksKey{}).(*LeaderAsks); shared {
		return ctx
	}
	return new(LeaderAsks).Share(ctx)
}

type questionLimitKey struct{}

type questionLimit struct {
	clock clock.Timeouts
	limit time.Duration
}

// WithQuestionLimit is ctx for OpenKeyValue, ReadLeadersState and HeldEntriesFrom, which then wait at most limit for
// the answer to each of their questions to the server. The deadline of ctx still ends them.
func WithQuestionLimit(ctx context.Context, clk clock.Timeouts, limit time.Duration) context.Context {
	return context.WithValue(ctx, questionLimitKey{}, questionLimit{clock: clk, limit: limit})
}

func withinQuestionLimit[T any](ctx context.Context, send func(ctx context.Context) (T, error)) (T, error) {
	each, limited := ctx.Value(questionLimitKey{}).(questionLimit)
	if !limited {
		return send(ctx)
	}
	ctx, cancel := clock.WithShownTimeout(each.clock, ctx, each.limit)
	defer cancel()
	return send(ctx)
}

func askLeader[T any](ctx context.Context, kv KeyValue, leaders func(T, error) bool, send func(ctx context.Context) (T, error)) (T, error) {
	ask := func(ctx context.Context) (T, error) { return withinQuestionLimit(ctx, send) }
	first, firstErr := ask(ctx)
	asks, shared := ctx.Value(leaderAsksKey{}).(*LeaderAsks)
	if leaders(first, firstErr) || shared && asks.unanswered.Load() {
		return first, firstErr
	}
	own := kv.owner.ownClock()
	end := own.Now().Add(leaderAskLimit)
	within, cancel := clock.WithShownTimeout(own, ctx, leaderAskLimit)
	defer cancel()
	for own.Sleep(within, leaderAskPause) == nil {
		next, err := ask(within)
		if errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
			return next, err
		}
		if err != nil && (within.Err() != nil || !own.Now().Before(end)) {
			break
		}
		if leaders(next, err) && !BucketMissing(err) {
			return next, err
		}
	}
	if err := ctx.Err(); err != nil {
		var none T
		return none, err
	}
	if shared {
		asks.unanswered.Store(true)
	}
	return first, firstErr
}

func notTheLeaders(err error) bool {
	code, _, answered := apiErrorCode(err)
	return answered && code == int(clusterNotAvailable) || errors.Is(err, ErrNotFromLeader) || BucketMissing(err)
}

// ReadLeadersState is ReadStreamState from the stream's leader alone. Where another server answers first, it
// asks again for up to a second (LeaderAsks), and then answers ErrNotFromLeader or that server's error. Only
// the first answer can say that the bucket is missing (BucketMissing).
func (kv KeyValue) ReadLeadersState(ctx context.Context) (StreamState, error) {
	state, err := askLeader(ctx, kv, func(state StreamState, err error) bool {
		return err == nil && state.FromLeader || BucketMissing(err) || err != nil && !notTheLeaders(err)
	}, func(ctx context.Context) (StreamState, error) {
		state, err := kv.ReadStreamState(ctx)
		eventline.APIError("KeyValue.ReadLeadersState", "STREAM.INFO", err)
		return state, err
	})
	if err == nil && !state.FromLeader {
		return StreamState{}, fmt.Errorf("read the stream of KV bucket %s: %w", kv.Bucket(), ErrNotFromLeader)
	}
	return state, err
}
