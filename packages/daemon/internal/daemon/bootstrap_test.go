package daemon

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/daemon/testsupport"
)

func TestMain(m *testing.M) {
	skipFixtures := os.Getenv(idleRigURLVariable) != "" || os.Getenv(replyOrderCopy) != ""
	testsupport.Main(m, skipFixtures, scratchDispatchTemplateMain)
}
