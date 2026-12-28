package policywrite

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	pgmigrate.PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt())
	os.Exit(testwait.Run(m))
}
