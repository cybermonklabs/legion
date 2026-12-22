package store

import (
	"fmt"
	"runtime"
	"testing"
)

// verdictTB is a testing.TB that records the verdict a helper reaches, a failure or a skip, and
// ends the helper's goroutine there, as testing.T ends a test's. Any other method of testing.TB
// panics on the nil TB it embeds, so a helper that goes on past a missing server fails the test.
type verdictTB struct {
	testing.TB
	verdict string
}

func (*verdictTB) Helper() {}

func (v *verdictTB) Fatal(args ...any) { v.end("fail: " + fmt.Sprint(args...)) }

func (v *verdictTB) Fatalf(format string, args ...any) {
	v.end("fail: " + fmt.Sprintf(format, args...))
}

func (v *verdictTB) Skip(args ...any) { v.end("skip: " + fmt.Sprint(args...)) }

func (v *verdictTB) Skipf(format string, args ...any) {
	v.end("skip: " + fmt.Sprintf(format, args...))
}

func (v *verdictTB) end(verdict string) {
	v.verdict = verdict
	runtime.Goexit()
}

// With BROKER_TEST_DATABASE_URL unset, testServerURL fails the test on GitHub Actions and skips it
// anywhere else, naming the variable and the server either way: store_test starts its own
// Postgres in CI, so a skip there would be a pass that tested nothing, and a cache would keep it.
func TestTestServerURLFailsInCIWhenItsPostgresIsMissing(t *testing.T) {
	// Not parallel: it sets BROKER_TEST_DATABASE_URL and GITHUB_ACTIONS with t.Setenv.
	const missing = "BROKER_TEST_DATABASE_URL must be set to run Postgres store tests"
	for _, row := range []struct{ githubActions, want string }{
		{"true", "fail: " + missing},
		{"", "skip: " + missing},
	} {
		t.Run("GITHUB_ACTIONS="+row.githubActions, func(t *testing.T) {
			t.Setenv("BROKER_TEST_DATABASE_URL", "")
			t.Setenv("GITHUB_ACTIONS", row.githubActions)
			var tb verdictTB
			done := make(chan struct{})
			go func() {
				defer close(done)
				testServerURL(&tb)
			}()
			<-done
			if tb.verdict != row.want {
				t.Errorf("testServerURL with no BROKER_TEST_DATABASE_URL: %q, want %q", tb.verdict, row.want)
			}
		})
	}
}
