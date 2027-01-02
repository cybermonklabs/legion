package graphcensus_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
