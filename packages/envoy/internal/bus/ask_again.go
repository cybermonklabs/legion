package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type askAgainKey struct{}

type askAgain struct{ wait, pause time.Duration }

// AskAgain is ctx under which each read made of a leader is asked again, pause after a try that no
// leader answered, until one answers it or ctx ends. nats-server leaves a request unanswered while
// the stream it names elects a leader, so a read made once under a ctx of minutes would wait them
// all out. A caller whose reads end within seconds needs none of it: its own caller asks again.
//
// The reads are the stream message gets (LastBySubject, NextBySubject, MessageAt), StreamStatus,
// each page apart, the guard's reads of a subject (ReadSubject, CreateIfAbsent), and the create of a
// reader's consumer (OpenReader), under a new name each time. A try is unanswered when wait passes
// before its answer, when no responder takes it, when the server answers that the cluster has no
// leader for it (error 10008), and when the copy that answers does not lead the stream. Every other
// answer is definite and is the read's: a refusal, no message found, and the end of the client's
// connection. No unanswered try is ever read as an absence.
//
// No write is ever sent again: the write CreateIfAbsent makes between its reads keeps its one send,
// and one whose answer is lost is ErrUnacknowledged as under any other ctx. No pull of a consumer is
// made again either, since one with no answer may have taken messages that never arrived: it ends the
// reader (ErrPullUnanswered).
func AskAgain(ctx context.Context, wait, pause time.Duration) context.Context {
	return context.WithValue(ctx, askAgainKey{}, askAgain{wait: wait, pause: pause})
}

func asksAgain(ctx context.Context) (askAgain, bool) {
	again, ok := ctx.Value(askAgainKey{}).(askAgain)
	return again, ok
}

// askLeader is ask, one request to a leader made under the context it is handed, asked again as
// AskAgain says where ctx carries it, and made once under ctx itself where it does not.
func askLeader[T any](ctx context.Context, ask func(ctx context.Context) (T, error)) (T, error) {
	again, ok := asksAgain(ctx)
	if !ok {
		return ask(ctx)
	}
	for {
		try, cancel := context.WithTimeout(ctx, again.wait)
		answer, err := ask(try)
		silent := noLeaderAnswered(ctx, try, err)
		cancel()
		if !silent {
			return answer, err
		}
		pause := time.NewTimer(again.pause)
		select {
		case <-pause.C:
		case <-ctx.Done():
			pause.Stop()
			return answer, ctx.Err()
		}
	}
}

// noLeaderAnswered reports whether err, the end of a request made under try, a bound of its own within
// ctx, is no leader's answer, while ctx lasts.
func noLeaderAnswered(ctx, try context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if try.Err() != nil || errors.Is(err, nats.ErrNoResponders) {
		return true
	}
	var refusal *jetstream.APIError
	var follower notLeaderError
	return errors.As(err, &refusal) && refusal.ErrorCode == clusterNotAvailable || errors.As(err, &follower)
}

// notLeaderError is an answer about a stream from a copy that does not lead it.
type notLeaderError string

func (e notLeaderError) Error() string { return string(e) }
