package ciphertest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestMain runs the package's tests through storetest.Main, which drops the test binary's own
// database that storetest.URL makes each test's schema in. In the child of
// TestARigOnADatabaseOfItsOwnLeavesRunNothingToDrop it runs them through no Main, as a package
// whose rigs all take WithDatabaseOfItsOwn does.
func TestMain(m *testing.M) {
	if os.Getenv(ownDatabaseChildEnv) != "" {
		os.Exit(m.Run())
	}
	os.Exit(storetest.Main(m))
}
