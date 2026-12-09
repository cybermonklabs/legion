package testdb

import (
	"os"
	"testing"
)

// SkipOutsideCI skips a test whose service is missing, saying what is missing, and fails it with
// the same words on GitHub Actions, where GITHUB_ACTIONS is "true" in each step of each job: the
// job there is given the service the test needs, so a skip would hide the one run that counts, and
// a cached skip would read as a pass. CI is not read, since an agent's shell sets CI=true too. It
// is the rule of Envoy's internal/testpg/testdb.SkipOutsideCI, which this module cannot import.
func SkipOutsideCI(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}
