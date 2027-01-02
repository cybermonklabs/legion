package store

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/pgmigrate/pgmigratetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestMain(m *testing.M) {
	pgmigratetest.PanicOnZeroDeadlineCuts(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
