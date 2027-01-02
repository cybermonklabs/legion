package store_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.UnderWriteOracle(func() int { return store.RunTestsForTest(m) }))
}
