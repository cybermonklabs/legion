package lockobserve

import (
	"context"
	"time"
)

// Outcome distinguishes a take from an ignored reentrant or absent row and a failed call.
type Outcome uint8

const (
	Taken Outcome = iota + 1
	Ignored
	Failed
)

// Observer receives elapsed waits for takes, refusals of try-locks, and ended holds.
type Observer interface {
	LockWaited(label string, wait time.Duration, took bool)
	LockHeld(label string, held time.Duration)
}

// A liveObserver also samples waits before a blocking statement returns.
type liveObserver interface {
	LockWaitStarted(label string, start time.Time) func(time.Time, Outcome)
}

type scopeKey struct{}

// Scope owns the timing records of a transaction and its savepoints. The transaction
// keeps it on one goroutine and ends the records after PostgreSQL returns from close.
type Scope struct {
	observer Observer
	holds    []hold
}

type hold struct {
	label string
	id    any
	start time.Time
}

func NewScope(observer Observer) *Scope {
	if observer == nil {
		return nil
	}
	return &Scope{observer: observer}
}

func WithScope(ctx context.Context, scope *Scope) context.Context {
	if scope == nil && From(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, scopeKey{}, scope)
}

func From(ctx context.Context) *Scope {
	scope, _ := ctx.Value(scopeKey{}).(*Scope)
	return scope
}

// Wait is one blocking call. A successful Finish returns the start of its hold.
type Wait struct {
	scope    *Scope
	observer Observer
	label    string
	start    time.Time
	live     func(time.Time, Outcome)
}

// Active reports whether the wait has an observer.
func (w Wait) Active() bool { return w.observer != nil }

func Start(observer Observer, label string) Wait {
	if observer == nil {
		return Wait{}
	}
	w := Wait{observer: observer, label: label, start: time.Now()}
	if live, ok := observer.(liveObserver); ok {
		w.live = live.LockWaitStarted(label, w.start)
	}
	return w
}

func (s *Scope) Wait(label string) Wait {
	if s == nil {
		return Wait{}
	}
	w := Start(s.observer, label)
	w.scope = s
	return w
}

// WaitFirst omits observation when the transaction already holds this lock.
// It does not skip the caller's statement.
func (s *Scope) WaitFirst(label string, id any) Wait {
	if s == nil || s.holdsID(label, id) {
		return Wait{}
	}
	return s.Wait(label)
}

func (s *Scope) holdsID(label string, id any) bool {
	if id != nil {
		for _, held := range s.holds {
			if held.label == label && held.id == id {
				return true
			}
		}
	}
	return false
}

// Finish ends the wait. A comparable non-nil id identifies a re-entry into the
// same lock. A nil id means this call has no distinct identity in its scope.
func (w Wait) Finish(id any, outcome Outcome) time.Time {
	if w.observer == nil {
		return time.Time{}
	}
	now := time.Now()
	if outcome == Taken && w.scope != nil {
		if w.scope.holdsID(w.label, id) {
			outcome = Ignored
		}
		if outcome == Taken {
			w.scope.holds = append(w.scope.holds, hold{w.label, id, now})
		}
	}
	if w.live != nil {
		w.live(now, outcome)
	} else if outcome == Taken {
		w.observer.LockWaited(w.label, now.Sub(w.start), true)
	}
	if outcome == Taken {
		return now
	}
	return time.Time{}
}

// Mark takes a savepoint checkpoint. A release keeps holds in the parent.
func (s *Scope) Mark() int {
	if s == nil {
		return 0
	}
	return len(s.holds)
}

// EndFrom drains the holds acquired after mark. Use zero to end the transaction.
func (s *Scope) EndFrom(mark int) {
	if s == nil || mark == len(s.holds) {
		return
	}
	holds := s.holds[mark:]
	s.holds = s.holds[:mark]
	now := time.Now()
	for _, h := range holds {
		s.observer.LockHeld(h.label, now.Sub(h.start))
	}
	clear(holds)
}
