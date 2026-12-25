package testwait

import (
	"testing"
	"testing/synctest"
	"time"
)

func Idle(t testing.TB, d time.Duration, why string) {
	t.Helper()
	requireWhy(t, "Idle", why, "which timer of the code's own its span outlasts, and why")
	synctest.Wait()
	synctest.Sleep(d)
}

func Bubble(t *testing.T, f func(t testing.TB)) {
	t.Helper()
	deadline, bounded := t.Deadline()
	left := time.Until(deadline)
	synctest.Test(t, func(t *testing.T) {
		f(bubbled{T: t, deadline: time.Now().Add(left), bounded: bounded})
	})
}

type bubbled struct {
	*testing.T
	deadline time.Time
	bounded  bool
}

func (b bubbled) Deadline() (time.Time, bool) { return b.deadline, b.bounded }
