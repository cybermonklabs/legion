package testdb

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/testskip"
)

// ServerDSN is the server LEGION_TEST_PG_DSN names. Where the variable is unset there is no
// Postgres to run the test against, and testskip.SkipOutsideCI skips the test with SkipMessage, or
// fails it with SkipMessage on GitHub Actions: each CI target that runs the test starts its server,
// so a skip there would be a pass that tested nothing, and the remote cache would keep it.
func ServerDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(dsnName)
	if dsn == "" {
		testskip.SkipOutsideCI(t, "%s", SkipMessage)
	}
	return dsn
}
