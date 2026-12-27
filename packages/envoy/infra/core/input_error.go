package core

import "fmt"

type InputError struct {
	Input string
	Err   error
}

func (e *InputError) Error() string { return e.Err.Error() }
func (e *InputError) Unwrap() error { return e.Err }

func InputErrorf(input, format string, args ...any) error {
	return &InputError{Input: input, Err: fmt.Errorf(format, args...)}
}

// PairRefusal refuses one input of a pair given without the other, naming the missing one and
// saying why; it is nil when both or neither are given.
func PairRefusal(a string, aGiven bool, b string, bGiven bool, why string) error {
	switch {
	case aGiven == bGiven:
		return nil
	case aGiven:
		return InputErrorf(b, "%s is required with %s: %s", b, a, why)
	default:
		return InputErrorf(a, "%s is required with %s: %s", a, b, why)
	}
}
