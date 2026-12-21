package testdb

import (
	"os"
	"testing"
)

// SkipOutsideCI skips a test whose server is missing, saying what is missing, and fails it with
// the same words on GitHub Actions, where GITHUB_ACTIONS is "true" in each step of each job: each
// CI target that runs the test starts its server, so a skip there would be a pass that tested
// nothing, and the remote cache would keep it. CI is not read, since an agent's shell sets CI=true
// too. It is the rule of packages/envoy/internal/testpg/testdb's SkipOutsideCI, which this module
// cannot import.
func SkipOutsideCI(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// ServerDSN is the server LEGION_TEST_PG_DSN names. Where the variable is unset there is no
// Postgres to run the test against, and SkipOutsideCI skips the test with SkipMessage, or fails
// it with SkipMessage on GitHub Actions.
func ServerDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(dsnName)
	if dsn == "" {
		SkipOutsideCI(t, "%s", SkipMessage)
	}
	return dsn
}
