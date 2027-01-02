package agentrun_test

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(noticeRunnerVariable); dir != "" {
		os.Exit(runNoticeRunner(dir))
	}
	os.Exit(testbuild.Main(m.Run))
}
