package storetest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
)

func TestMain(m *testing.M) {
	// Named child tests need no cluster of their own. Their exact -test.run
	// selector also prevents recursive spawning if TestMain is absent.
	if os.Getenv(lockWaitChildURL) != "" || os.Getenv(fixedRolesChildURL) != "" {
		os.Exit(m.Run())
	}
	os.Exit(pgcluster.Main(m))
}
