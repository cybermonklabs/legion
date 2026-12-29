package daemon

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/daemon/testsupport"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestMain(m *testing.M) {
	skipFixtures := os.Getenv(idleRigURLVariable) != "" || os.Getenv(replyOrderCopy) != ""
	testsupport.Main(m, skipFixtures, func(run func() int) int {
		return testpg.Main("legion_daemon_test", func() int {
			return testbuild.Main(func() int { return scratchDispatchTemplateMain(run) })
		})
	})
}
