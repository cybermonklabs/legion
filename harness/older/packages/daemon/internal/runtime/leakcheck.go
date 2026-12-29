package runtime

import "errors"

type LeakCheckRefusal struct{ Cause string }

func (e LeakCheckRefusal) Error() string { return e.Cause }

func LeakCheckCause(err error) string {
	var refusal LeakCheckRefusal
	if errors.As(err, &refusal) {
		return refusal.Cause
	}
	return ""
}
