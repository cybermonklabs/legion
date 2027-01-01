package core

import (
	"context"
	"sync"
)

type firstAnswersKey struct{}

type resolutionRoundKey struct{}

type roundQuestion struct {
	round int
	key   any
}

type firstAnswers struct {
	mu   sync.Mutex
	held map[roundQuestion]any
}

func withFirstAnswers(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstAnswersKey{}, &firstAnswers{held: map[roundQuestion]any{}})
}

// FirstAnswer answers what read answered when the request first asked for key, its error included,
// so a write that a block schema install repeats is judged by what GitHub said to its first run.
// Each round of ResolveThenLock asks anew: its answers belong to that round alone, in each run.
// Outside UnderDecodedWriteSchema it reads.
func FirstAnswer[T any](ctx context.Context, key any, read func() (T, error)) (T, error) {
	answers, held := ctx.Value(firstAnswersKey{}).(*firstAnswers)
	if !held {
		return read()
	}
	round, _ := ctx.Value(resolutionRoundKey{}).(int)
	question := roundQuestion{round: round, key: key}
	type outcome struct {
		value T
		err   error
	}
	answers.mu.Lock()
	first, asked := answers.held[question].(outcome)
	answers.mu.Unlock()
	if asked {
		return first.value, first.err
	}
	first.value, first.err = read()
	answers.mu.Lock()
	answers.held[question] = first
	answers.mu.Unlock()
	return first.value, first.err
}
