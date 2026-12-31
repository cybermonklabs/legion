package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

// LeaderAskLimit is how long a read asks again for the answer of the stream's leader (LeaderAsks). A caller that
// gives a read less time than this and its first answer take together hears that the time is up, and not why.
const LeaderAskLimit = time.Second

const leaderAskPause = 50 * time.Millisecond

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

func askLeader[T any](ctx context.Context, owner *Client, leaders func(T, error) bool, ask func(ctx context.Context) (T, error)) (T, error) {
	first, firstErr := ask(ctx)
	asks, shared := ctx.Value(leaderAsksKey{}).(*LeaderAsks)
	if leaders(first, firstErr) || shared && asks.unanswered.Load() {
		return first, firstErr
	}
	own := owner.ownClock()
	end := own.Now().Add(LeaderAskLimit)
	within, cancel := clock.WithShownTimeout(own, ctx, LeaderAskLimit)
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

// AskLeader asks again, for up to a second (LeaderAsks), where the error of ask says that a server answered that
// does not lead the stream, and then answers the first error. Only the first answer can say that the stream is
// missing.
func AskLeader[T any](ctx context.Context, ask func(ctx context.Context) (T, error)) (T, error) {
	return askLeader(ctx, nil, leadersAnswer[T], ask)
}

// AnsweredByLeader is the check of who answered a question about a stream: cluster and copies, the number of
// the stream's copies, are the answer's own. The error wraps ErrNotFromLeader.
func AnsweredByLeader(cluster *jetstream.ClusterInfo, copies int) error {
	return answeredByLeader(cluster, copies)
}

func notTheLeaders(err error) bool {
	code, _, answered := apiErrorCode(err)
	return answered && code == int(clusterNotAvailable) || errors.Is(err, ErrNotFromLeader) || errors.Is(err, ErrNoLeaderAnswer) || BucketMissing(err)
}

func leadersAnswer[T any](_ T, err error) bool { return BucketMissing(err) || !notTheLeaders(err) }

// AskStreamLeader is ask's answer from the stream's leader alone. ask sends one STREAM.INFO on conn, and led
// takes from its answer the stream's cluster and its number of copies. Where another server answers first,
// AskStreamLeader asks again for up to a second (LeaderAsks), and then answers ErrNotFromLeader or that
// server's error. Only the first answer can say that the stream is missing.
func AskStreamLeader[T any](ctx context.Context, conn *nats.Conn, ask func(ctx context.Context) (T, error), led func(T) (cluster *jetstream.ClusterInfo, copies int)) (T, error) {
	return askLeader(ctx, clientOwning(conn), leadersAnswer[T], func(ctx context.Context) (T, error) {
		answer, err := ask(ctx)
		if err == nil {
			err = answeredByLeader(led(answer))
		}
		return answer, err
	})
}

// ReadLeadersState is ReadStreamState from the stream's leader alone. Where another server answers first, it
// asks again for up to a second (LeaderAsks), and then answers ErrNotFromLeader or that server's error. Only
// the first answer can say that the bucket is missing (BucketMissing).
func (kv KeyValue) ReadLeadersState(ctx context.Context) (StreamState, error) {
	state, err := askLeader(ctx, kv.owner, func(state StreamState, err error) bool {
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
