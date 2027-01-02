//go:build !testhooks

package launcher

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const execsTests = false

func (p *poolLink) testExec(_ context.Context, f shimwire.LauncherTestExec) shimwire.LauncherTestExecResult {
	return shimwire.LauncherTestExecResult{ID: f.ID, ExitCode: -1, Error: "this launcher is built without the testhooks tag, so it runs no launcher_test_exec"}
}
