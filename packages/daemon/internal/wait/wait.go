package wait

import (
	"errors"
	"fmt"
	"time"
)

// MaxWaitAhead is the longest delay a declared wait may request.
const MaxWaitAhead = 24 * time.Hour

var ErrWaiting = errors.New("waiting")

func New(text string) error {
	return &waiting{err: errors.New(text)}
}

func Errorf(format string, args ...any) error {
	return &waiting{err: fmt.Errorf(format, args...)}
}

type waiting struct{ err error }

func (w *waiting) Error() string { return w.err.Error() }

func (w *waiting) Unwrap() error { return w.err }

func (w *waiting) Is(target error) bool { return target == ErrWaiting }

func Until(at time.Time, text string) error {
	return &until{waiting: waiting{err: errors.New(text)}, at: at}
}

func UntilAt(err error) (time.Time, bool) {
	var w *until
	if !errors.As(err, &w) {
		return time.Time{}, false
	}
	return w.at, true
}

// HeldFor is Until with the name of the hold, which the holder's wake reads to find the rows it
// releases. A reader of the name decides on it; the text of the error is for people alone.
func HeldFor(at time.Time, name, text string) error {
	return &until{waiting: waiting{err: errors.New(text)}, at: at, heldFor: name}
}

func HoldName(err error) (string, bool) {
	var w *until
	if !errors.As(err, &w) || w.heldFor == "" {
		return "", false
	}
	return w.heldFor, true
}

type until struct {
	waiting
	at      time.Time
	heldFor string
}

func Routine(err error) error {
	return &routine{err: err}
}

func OnlyRoutine(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *routine:
		return true
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		for _, child := range children {
			if !OnlyRoutine(child) {
				return false
			}
		}
		return len(children) > 0
	case interface{ Unwrap() error }:
		return OnlyRoutine(e.Unwrap())
	default:
		return false
	}
}

type routine struct{ err error }

func (r *routine) Error() string { return r.err.Error() }

func (r *routine) Unwrap() error { return r.err }
