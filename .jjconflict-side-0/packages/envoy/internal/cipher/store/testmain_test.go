package store

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigratetest.PanicOnZeroDeadlineCuts(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
