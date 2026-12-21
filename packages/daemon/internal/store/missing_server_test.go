package store

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// With LEGION_TEST_PG_DSN unset, testDSN fails the test on GitHub Actions and skips it anywhere
// else, naming the variable either way: store_test starts its own Postgres in CI, so a skip there
// would be a pass that tested nothing, and a cache would keep it.
func TestTestDSNFailsInCIWhenItsPostgresIsMissing(t *testing.T) {
	// Not parallel: it sets LEGION_TEST_PG_DSN and GITHUB_ACTIONS with t.Setenv.
	for _, row := range []struct{ githubActions, want string }{
		{"true", "fail: "},
		{"", "skip: "},
	} {
		t.Run("GITHUB_ACTIONS="+row.githubActions, func(t *testing.T) {
			t.Setenv("LEGION_TEST_PG_DSN", "")
			t.Setenv("GITHUB_ACTIONS", row.githubActions)
			var tb verdictTB
			done := make(chan struct{})
			go func() {
				defer close(done)
				testDSN(&tb)
			}()
			testwait.Receive(t, "testDSN's verdict", done)
			if !strings.HasPrefix(tb.verdict, row.want) || !strings.Contains(tb.verdict, "LEGION_TEST_PG_DSN is unset") {
				t.Errorf("testDSN with no LEGION_TEST_PG_DSN: %q, want a verdict that opens with %q and names the variable", tb.verdict, row.want)
			}
		})
	}
}
