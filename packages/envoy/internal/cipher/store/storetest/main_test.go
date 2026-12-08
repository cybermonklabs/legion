package storetest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
)

func TestMain(m *testing.M) {
	// The marked child runs only the held-template-lock role, never a server.
	if os.Getenv(lockWaitChildURL) != "" {
		os.Exit(m.Run())
	}
	os.Exit(pgcluster.Main(m))
}
