package testcleanup

import "testing"

func Add(tb testing.TB, f func()) {
	tb.Cleanup(func() {
		run := f
		f = nil
		run()
	})
}
