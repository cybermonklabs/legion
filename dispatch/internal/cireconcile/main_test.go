package cireconcile

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}
