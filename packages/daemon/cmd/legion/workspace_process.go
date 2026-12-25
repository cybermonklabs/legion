package main

import (
	"io"
	"os"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type workspaceProcess struct {
	environ             []string
	clock               workspace.Clock
	fetchBound          time.Duration
	newRunner           func(environ []string, timeout time.Duration, tools map[string]string) workspace.Runner
	standardLog         bool
	vwsRun, virtualRoot string
}

func processWorkspace() workspaceProcess {
	return workspaceProcess{environ: os.Environ(), clock: clock.Real(), newRunner: noReaperRunner, standardLog: true}
}

func noReaperRunner(environ []string, timeout time.Duration, tools map[string]string) workspace.Runner {
	return workspace.NewPodRunner(procgroup.NoReaper, environ, timeout, tools)
}

func (p workspaceProcess) logs(stderr io.Writer) (restore func()) {
	if !p.standardLog {
		return func() {}
	}
	return podLogs(stderr)
}

func (p workspaceProcess) lookup(name string) (string, bool) {
	return envLookup(p.environ, name)
}

func (p workspaceProcess) getenv(name string) string {
	return envValue(p.environ, name)
}

func (p workspaceProcess) tempDir() string {
	if dir := p.getenv("TMPDIR"); dir != "" {
		return dir
	}
	return "/tmp"
}

// runner is the process's runner. Under a role's shim it records its git's refusals on the role's
// receipts input.
func (p workspaceProcess) runner(timeout time.Duration, tools map[string]string) workspace.Runner {
	run := p.newRunner(p.environ, timeout, tools)
	if receipts := roleReceipts(p.environ); receipts != nil {
		run = workspace.RecordingGitRefusals(run, receipts)
	}
	return run
}

var (
	roleReceiptsOnce sync.Once
	roleReceiptsFile *os.File
)

// roleReceipts is the receipts input of the role's shim this process runs under, opened once;
// nil outside a role's shim.
func roleReceipts(environ []string) io.Writer {
	roleReceiptsOnce.Do(func() { roleReceiptsFile, _ = ghContainerLog(clicmd.EnvironmentOf(environ)) })
	if roleReceiptsFile == nil {
		return nil
	}
	return roleReceiptsFile
}
