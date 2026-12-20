package notify

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// INFRA-6469 control, never merged: no BUILD rule compiles this file, so it reaches a test only as
// a file of //packages/daemon:go_test_sources. fixtureenv_test must name this package, whose
// TestMain guards outside guardingPackages; testtmp_test must name the os.TempDir placement.
func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	_ = os.TempDir()
	os.Exit(m.Run())
}
