package testdb

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/testskip"
)

func ServerDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(dsnName)
	if dsn == "" {
		RequireUnderBazel(t)
		testskip.SkipOutsideCI(t, "%s", SkipMessage)
	}
	return dsn
}
