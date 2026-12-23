package testdb

import (
	"os"
	"testing"
)

func SkipOutsideCI(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

func ServerDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(dsnName)
	if dsn == "" {
		RequireUnderBazel(t)
		SkipOutsideCI(t, "%s", SkipMessage)
	}
	return dsn
}
