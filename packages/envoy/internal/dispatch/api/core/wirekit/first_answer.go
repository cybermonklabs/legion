package wirekit

import (
	"context"
	"sync"
)

type firstAnswersKey struct{}

type firstAnswers struct {
	mu   sync.Mutex
	held map[any]any
}

func WithFirstAnswers(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstAnswersKey{}, &firstAnswers{held: map[any]any{}})
}

func DropFirstAnswers(ctx context.Context) {
	if answers, held := ctx.Value(firstAnswersKey{}).(*firstAnswers); held {
		answers.mu.Lock()
		clear(answers.held)
		answers.mu.Unlock()
	}
}

// FirstAnswer answers what read answered when the request first asked for key, its error included,
// so a write that a block schema install repeats is judged by what GitHub said to its first run.
// A later round of ResolveThenLock asks anew, and a repeat is then judged by what that round was told.
// Outside UnderDecodedWriteSchema it reads.
func FirstAnswer[T any](ctx context.Context, key any, read func() (T, error)) (T, error) {
	answers, held := ctx.Value(firstAnswersKey{}).(*firstAnswers)
	if !held {
		return read()
	}
	type outcome struct {
		value T
		err   error
	}
	answers.mu.Lock()
	first, asked := answers.held[key].(outcome)
	answers.mu.Unlock()
	if asked {
		return first.value, first.err
	}
	first.value, first.err = read()
	answers.mu.Lock()
	answers.held[key] = first
	answers.mu.Unlock()
	return first.value, first.err
}
