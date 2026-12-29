package main

import (
	"io"
	"os"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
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

func (p workspaceProcess) runner(timeout time.Duration, tools map[string]string) workspace.Runner {
	return p.newRunner(p.environ, timeout, tools)
}
