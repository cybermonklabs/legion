package logindb

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Together has the questions that wait at the same moment go to the database as one, on one connection and
// for one answer. No timer holds a question back: one that comes while fewer than atOnce are under way goes
// out at once, and those that come while all of these are under way are the next one.
//
// No question gets the answer of a read that began before it was asked, since what it asks about can have
// changed meanwhile. A question whose ctx ends leaves, and the read goes on for the others until none of
// them waits any more. A read that fails gives its error to each question in it.
type Together[Q, A any] struct {
	atOnce int
	send   func(ctx context.Context, take func() []Q) ([]A, error)

	mu      sync.Mutex
	running int
	next    *batch[Q, A]
}

type batch[Q, A any] struct {
	ctx     context.Context
	end     context.CancelFunc
	claimed bool
	asked   []*asked[Q, A]
	left    int
}

type asked[Q, A any] struct {
	question Q
	in       *batch[Q, A]
	answered chan answered[A]
}

type answered[A any] struct {
	answer A
	err    error
}

// NewTogether has ask answer the questions, one answer for each and in their order, at most atOnce times
// at the same moment and each time on a connection of pool. Questions join also while the connection is
// waited for, unless fewer than atOnce are under way: a connection that hangs while it opens would else hold
// up each new question, though another one is free.
func NewTogether[Q, A any](pool *pgxpool.Pool, atOnce int, ask func(ctx context.Context, conn *pgxpool.Conn, questions []Q) ([]A, error)) *Together[Q, A] {
	return &Together[Q, A]{atOnce: atOnce, send: func(ctx context.Context, take func() []Q) ([]A, error) {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("logindb: get a connection: %w", err)
		}
		defer conn.Release()
		return ask(ctx, conn, take())
	}}
}

// Ask answers question, or the error of the read that it was in, or the end of ctx.
func (t *Together[Q, A]) Ask(ctx context.Context, question Q) (A, error) {
	mine := t.join(question)
	select {
	case got := <-mine.answered:
		return got.answer, got.err
	case <-ctx.Done():
		t.leave(mine)
		var none A
		return none, fmt.Errorf("logindb: wait for an answer: %w", ctx.Err())
	}
}

func (t *Together[Q, A]) join(question Q) *asked[Q, A] {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.next == nil || t.next.claimed && t.running < t.atOnce {
		t.next = &batch[Q, A]{}
		t.next.ctx, t.next.end = context.WithCancel(context.Background())
		if t.running < t.atOnce {
			t.running++
			go t.run()
		}
	}
	mine := &asked[Q, A]{question: question, in: t.next, answered: make(chan answered[A], 1)}
	t.next.asked = append(t.next.asked, mine)
	t.next.left++
	return mine
}

func (t *Together[Q, A]) leave(mine *asked[Q, A]) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, open := mine.in, mine.in == t.next
	b.left--
	switch {
	case b.left == 0:
		b.end()
		if open {
			t.next = nil
		}
	case open:
		b.asked = slices.DeleteFunc(b.asked, func(one *asked[Q, A]) bool { return one == mine })
	}
}

func (t *Together[Q, A]) run() {
	for b := t.claim(); b != nil; b = t.claim() {
		answers, err := t.send(b.ctx, func() []Q { return t.take(b) })
		t.take(b)
		b.answer(answers, err)
	}
}

func (t *Together[Q, A]) claim() *batch[Q, A] {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.next == nil || t.next.claimed {
		t.running--
		return nil
	}
	t.next.claimed = true
	return t.next
}

func (t *Together[Q, A]) take(b *batch[Q, A]) []Q {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.next == b {
		t.next = nil
	}
	questions := make([]Q, len(b.asked))
	for i, one := range b.asked {
		questions[i] = one.question
	}
	return questions
}

func (b *batch[Q, A]) answer(answers []A, err error) {
	b.end()
	for i, one := range b.asked {
		got := answered[A]{err: err}
		if err == nil {
			got.answer = answers[i]
		}
		one.answered <- got
	}
}
