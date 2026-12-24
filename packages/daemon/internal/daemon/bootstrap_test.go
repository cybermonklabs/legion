package daemon

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/daemon/testsupport"
)

func TestMain(m *testing.M) {
	testsupport.Main(m, os.Getenv(idleRigURLVariable) != "", scratchDispatchTemplateMain)
}
