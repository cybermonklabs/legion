package store

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigratetest.PanicOnZeroDeadlineCuts(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
