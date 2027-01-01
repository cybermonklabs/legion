package githubtest

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	os.Exit(testwait.Run(m))
}
