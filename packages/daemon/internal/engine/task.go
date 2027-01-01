package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
)

type Kind string

type Repeat uint8

const (
	Final Repeat = iota + 1
	RetryUnspent
	Judge
)

func (r Repeat) valid() bool { return r >= Final && r <= Judge }

type FactMark struct {
	Kind            Kind
	Repeat          Repeat
	Source, EventID string
}

type Task struct {
	Name    string
	Keys    []Key
	Root    Root
	Fact    *FactMark
	Route   func(ctx context.Context, tx pg.Tx) ([]Key, error)
	Open    func(ctx context.Context) error
	message int64
}

type Turn struct{ Applies, FirstSeen bool }

type Outcome struct{ Unspent bool }

type Done struct {
	Turn Turn
	Ran  bool
}

type Submitter interface {
	Submit(ctx context.Context, t Task) (Done, error)
}

const maxTaskKeys = pg.MaxEngineLockKeys

var (
	ErrInvalidTask = errors.New("engine: invalid task")
	ErrSelfWait    = errors.New("engine: a running task cannot wait for another outside its transaction")
)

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
		if key.kind == kindGlobal {
			if slices.ContainsFunc(t.Keys, func(other Key) bool { return other != key }) {
				return invalid("the global key never shares a task with another key")
			}
			break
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
