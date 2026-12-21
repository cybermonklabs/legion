package main

import (
	"io"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Tests can substitute the process inputs without changing the environment or logger of other tests.
type workspaceProcess struct {
	environ     []string
	clock       workspace.Clock
	fetchBound  time.Duration
	newRunner   func(environ []string, timeout time.Duration, tools map[string]string) workspace.Runner
	standardLog bool
}

func processWorkspace() workspaceProcess {
	return workspaceProcess{environ: os.Environ(), clock: clock.Real(), newRunner: noReaperRunner, standardLog: true}
}

// workspace-init is a Kubernetes entry point; its children must read the container's Git settings.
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

// tempDir is the environment's TMPDIR, or /tmp where it names none (os.TempDir).
func (p workspaceProcess) tempDir() string {
	if dir := p.getenv("TMPDIR"); dir != "" {
		return dir
	}
	return "/tmp"
}

func (p workspaceProcess) runner(timeout time.Duration, tools map[string]string) workspace.Runner {
	return p.newRunner(p.environ, timeout, tools)
}
