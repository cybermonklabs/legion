package store

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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

func TestTestDSNFailsInCIWhenItsPostgresIsMissing(t *testing.T) {
	for _, row := range []struct{ name, bazel, githubActions, want string }{
		{"Bazel", "/runfiles", "", "fail: "},
		{"GitHub Actions", "", "true", "fail: "},
		{"plain Go", "", "", "skip: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("TEST_SRCDIR", row.bazel)
			t.Setenv("LEGION_TEST_PG_DSN", "")
			t.Setenv("GITHUB_ACTIONS", row.githubActions)
			var tb verdictTB
			testwait.Returns(t, "testDSN's verdict", func() { testDSN(&tb) })
			if !strings.HasPrefix(tb.verdict, row.want) || !strings.Contains(tb.verdict, "LEGION_TEST_PG_DSN is unset") {
				t.Errorf("testDSN with no LEGION_TEST_PG_DSN: %q, want a verdict that opens with %q and names the variable", tb.verdict, row.want)
			}
		})
	}
}
