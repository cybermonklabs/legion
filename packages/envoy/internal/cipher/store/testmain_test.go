package store

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
