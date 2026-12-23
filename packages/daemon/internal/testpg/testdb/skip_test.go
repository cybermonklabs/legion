package testdb

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func verdictOf(t *testing.T, helper func(testing.TB)) string {
	var tb verdictTB
	testwait.Returns(t, "the helper's verdict", func() { helper(&tb) })
	return tb.verdict
}

// A test whose Postgres is missing, with LEGION_TEST_PG_DSN unset, fails on GitHub Actions with
// SkipMessage, which names the variable and the server, and skips with the same words anywhere
// else: each CI target that runs these tests starts the server, so a skip there would be a pass
// that tested nothing, and a cache would keep it.
func TestAMissingServerFailsTheTestInCIAndSkipsItElsewhere(t *testing.T) {
	// Not parallel: it sets LEGION_TEST_PG_DSN and GITHUB_ACTIONS with t.Setenv.
	template := Template{migrate: func(context.Context, string) error { return nil }}
	helpers := []struct {
		name string
		call func(testing.TB)
	}{
		{"ServerDSN", func(tb testing.TB) { ServerDSN(tb) }},
		{"PlainDatabase", func(tb testing.TB) { PlainDatabase(tb, "testdb_missing_server") }},
		{"Database", func(tb testing.TB) { Database(tb, "testdb_missing_server") }},
		{"DSNFile", func(tb testing.TB) { DSNFile(tb, "testdb_missing_server") }},
		{"Template.Clone", func(tb testing.TB) { template.Clone(tb, "testdb_missing_server") }},
	}
	for _, row := range []struct{ githubActions, want string }{
		{"true", "fail: " + SkipMessage},
		{"", "skip: " + SkipMessage},
		{"false", "skip: " + SkipMessage},
	} {
		for _, helper := range helpers {
			t.Run(helper.name+"/GITHUB_ACTIONS="+row.githubActions, func(t *testing.T) {
				t.Setenv("LEGION_TEST_PG_DSN", "")
				t.Setenv("GITHUB_ACTIONS", row.githubActions)
				if got := verdictOf(t, helper.call); got != row.want {
					t.Errorf("%s with no LEGION_TEST_PG_DSN:\n%q\nwant\n%q", helper.name, got, row.want)
				}
			})
		}
	}
}
