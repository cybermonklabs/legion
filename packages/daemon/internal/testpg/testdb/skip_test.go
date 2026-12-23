package testdb

import (
	"runtime"
	"testing"
)

type dsnOutcome struct {
	testing.TB
	result string
}

func (o *dsnOutcome) Fatalf(string, ...any) { o.result = "fail"; runtime.Goexit() }
func (o *dsnOutcome) Skipf(string, ...any)  { o.result = "skip"; runtime.Goexit() }

func TestServerDSNFailsRatherThanSkippingInBazel(t *testing.T) {
	const dsn = "postgres://example@127.0.0.1:5433/example"
	for _, tc := range []struct {
		name, bazel, actions, dsn, want string
	}{
		{name: "Bazel with no server", bazel: "/runfiles", want: "fail"},
		{name: "Bazel with a server", bazel: "/runfiles", dsn: dsn, want: dsn},
		{name: "plain Go with no server", want: "skip"},
		{name: "plain Go with a server", dsn: dsn, want: dsn},
		{name: "GitHub Actions with no server", actions: "true", want: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_SRCDIR", tc.bazel)
			t.Setenv("GITHUB_ACTIONS", tc.actions)
			t.Setenv("LEGION_TEST_PG_DSN", tc.dsn)
			out := &dsnOutcome{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				out.result = ServerDSN(out)
			}()
			<-done
			if out.result != tc.want {
				t.Fatalf("ServerDSN outcome = %q, want %q", out.result, tc.want)
			}
		})
	}
}
