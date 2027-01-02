package mergebot_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this test", storetest.DatabaseURLEnv)
	}
}
