//go:build testhooks

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const execsTests = true

func (p *poolLink) testExec(ctx context.Context, f shimwire.LauncherTestExec) shimwire.LauncherTestExecResult {
	refuse := func(err error) shimwire.LauncherTestExecResult {
		return shimwire.LauncherTestExecResult{ID: f.ID, ExitCode: -1, Error: err.Error()}
	}
	if err := f.Validate(); err != nil {
		return refuse(err)
	}
	timeout := time.Duration(f.TimeoutMs) * time.Millisecond
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, f.Argv[0], f.Argv[1:]...)
	cmd.Dir = f.Dir
	stdout := &boundedOutput{limit: shimwire.MaxTestExecStreamBytes}
	stderr := &boundedOutput{limit: shimwire.MaxTestExecStreamBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	killed := procgroup.Configure(cmd)
	err := procgroup.Run(cmd, p.guard.starter())
	result := shimwire.LauncherTestExecResult{ID: f.ID, ExitCode: procgroup.ExitStatus(cmd.ProcessState)}
	result.Stdout, result.StdoutCut = stdout.taken()
	result.Stderr, result.StderrCut = stderr.taken()
	var exited *exec.ExitError
	switch {
	case killed() && ctx.Err() == nil:
		result.ExitCode, result.Ended = -1, fmt.Sprintf("stopped after its timeout of %s", timeout)
	case ctx.Err() != nil:
		return refuse(fmt.Errorf("the launcher's connection to the daemon ended while the command ran: %w", ctx.Err()))
	case errors.As(err, &exited):
		result.Ended = exited.String()
	case err != nil:
		return refuse(fmt.Errorf("run %s: %w", f.Argv[0], err))
	default:
		result.Ended = "exit status 0"
	}
	return result
}
