package mergewindow_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

const mergewindowTestParallelism = 2

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(mergewindowTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}

func requireDatabaseInCI(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		testdb.SkipOutsideCI(t, "set %s to run this acceptance test", storetest.DatabaseURLEnv)
	}
}
