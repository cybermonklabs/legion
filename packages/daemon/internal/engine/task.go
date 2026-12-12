package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// FactMark is what a fact task marks in its opening statements: its event id under its source in
// processed_events, and the policy that decides what a repeat of that id does (Turn).
type FactMark struct {
	Kind            Kind
	Repeat          Repeat
	Source, EventID string
}

// Task is one write the engine runs: at most one task runs on each of its keys at a time.
//
// Open opens exactly one write transaction on the ctx it is given and calls Body inside it, which
// runs the task's opening statements and then its handlers. The engine calls Open on the
// submitting goroutine once the task heads the queue of each of its keys and a worker is free; it
// holds no connection before that.
type Task struct {
	// Name says what the task is, for logs.
	Name string
	// Keys are what the task holds while it runs: at least one, at most maxTaskKeys, and Global
	// only alone.
	Keys []Key
	// Root is the tree root the task's work belongs to (Series.TreeCommitsInFlight).
	Root Root
	// Fact is the fact the task marks; nil marks nothing.
	Fact *FactMark
	// Route reads, inside the task's transaction after its opening statements, the keys the task
	// must hold now; a task whose keys moved runs again on them (RerouteError). Nil checks no route.
	Route func(ctx context.Context, tx pg.Tx) ([]Key, error)
	// Open runs the task: it opens one write transaction on ctx and calls Body in it.
	Open func(ctx context.Context) error
	// message is the id of the messages row the task consumes; only the pump sets it.
	message int64
}

// Turn is what the task's fact mark decided: FirstSeen is that this delivery made the mark, and
// Applies is that the handlers run (FirstSeen for Final and RetryUnspent, always for Judge).
type Turn struct{ Applies, FirstSeen bool }

// Outcome is what a task's handlers answer the engine: Unspent leaves the fact as if not applied.
type Outcome struct{ Unspent bool }

// Done is what Submit answers for a task that ran: its Turn, and Ran false for a message another
// delivery consumed before.
type Done struct {
	Turn Turn
	Ran  bool
}

// Submitter runs tasks: the engine, or Alone for a pool with no engine.
type Submitter interface {
	Submit(ctx context.Context, t Task) (Done, error)
}

// maxTaskKeys bounds the keys of one task, so the per-key queues hold at most
// maxTaskKeys × QueueBound places.
const maxTaskKeys = 16

var (
	// ErrInvalidTask is Submit's refusal of a task it cannot run: no keys or an invalid one, more
	// than maxTaskKeys keys, Global beside another key, no Root, no Open, or a fact mark with no
	// kind, id or policy. The error says which.
	ErrInvalidTask = errors.New("engine: invalid task")
	// ErrSelfWait is Submit's refusal of a task on a key the submitting context's own task holds
	// outside its transaction: the new task would wait for the task that waits for it.
	ErrSelfWait = errors.New("engine: a task submits a task on a key it holds and would wait for itself")
)

// checkTask returns ErrInvalidTask, saying why, for a task Submit cannot run.
func checkTask(t *Task) error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w %q: %s", ErrInvalidTask, t.Name, fmt.Sprintf(format, args...))
	}
	if len(t.Keys) == 0 {
		return invalid("it names no key")
	}
	if len(t.Keys) > maxTaskKeys {
		return invalid("it names %d keys, more than maxTaskKeys (%d)", len(t.Keys), maxTaskKeys)
	}
	for _, key := range t.Keys {
		if !key.valid() {
			return invalid("key %q is not a valid key", key.String())
		}
		if key.kind == kindGlobal && len(lockOrder(t.Keys)) > 1 {
			return invalid("the global key never shares a task with another key")
		}
	}
	if !t.Root.valid() {
		return invalid("it names no root")
	}
	if t.Open == nil {
		return invalid("it has no Open")
	}
	if f := t.Fact; f != nil {
		if f.Kind == "" || f.Source == "" || f.EventID == "" {
			return invalid("its fact mark needs a kind, a source and an event id")
		}
		if !f.Repeat.valid() {
			return invalid("its fact %s has no repeat policy", f.Kind)
		}
	}
	return nil
}

// overlaps reports whether a and b share a key.
func overlaps(a, b []Key) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
