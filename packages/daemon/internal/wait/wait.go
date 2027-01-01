package wait

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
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

type until struct {
	waiting
	at time.Time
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

func OnlyWaits(err error, also ...error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *waiting, *until, *routine:
		return true
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		for _, child := range children {
			if !OnlyWaits(child, also...) {
				return false
			}
		}
		return len(children) > 0
	case interface{ Unwrap() error }:
		return OnlyWaits(e.Unwrap(), also...)
	default:
		// == panics on two errors of one type that is not comparable, such as a slice.
		// An error of such a type matches no name, as errors.Is matches no such target.
		if !reflect.TypeOf(err).Comparable() {
			return false
		}
		return err == ErrWaiting || slices.Contains(also, err)
	}
}

type routine struct{ err error }

func (r *routine) Error() string { return r.err.Error() }

func (r *routine) Unwrap() error { return r.err }
