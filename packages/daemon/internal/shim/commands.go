package shim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func (s *shim) answer(command func()) {
	s.commandsInFlight.Add(1)
	s.commandRuns.Add(1)
	go func() {
		defer s.commandRuns.Done()
		defer s.commandsInFlight.Add(-1)
		command()
	}()
}

func (s *shim) endCommands() {
	s.commandsEnded.CompareAndSwap(0, int64(time.Since(s.started)))
	s.cancelCommands()
}

func (s *shim) sinceCommandsEnded() time.Duration {
	if ended := s.commandsEnded.Load(); ended != 0 {
		return time.Since(s.started) - time.Duration(ended)
	}
	return 0
}

func (s *shim) drainCommands() {
	if s.commandsInFlight.Load() == 0 {
		return
	}
	s.endCommands()
	returned := make(chan struct{})
	go func() {
		s.commandRuns.Wait()
		close(returned)
	}()
	spent := s.sinceCommandsEnded()
	bound := max(procgroup.StopGraceNow()+procgroup.WaitDelayNow()-spent, 0)
	select {
	case <-returned:
	case <-s.clock.After(bound):
		s.log.Printf("[worker-shim] a command the daemon asked for is still running %v after it was ended; leaving it", s.sinceCommandsEnded())
	}
}

type openedWorkspace struct {
	dir   string
	jj    string
	runIn func(dir string, args ...string) (string, error)
}

func (s *shim) openWorkspace(budget time.Duration) (opened openedWorkspace, done context.CancelFunc, err error) {
	dir := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE")
	if dir == "" {
		return openedWorkspace{}, nil, errors.New("worker-shim: LEGION_WORKSPACE is not set; no workspace to read")
	}
	return openWorkspaceAt(s.commands, s.clock, s.children.Starter(), dir, s.cfg.Env, budget)
}

func openWorkspaceAt(ctx context.Context, clock Clock, start procgroup.Starter, dir string, env []string, budget time.Duration) (openedWorkspace, context.CancelFunc, error) {
	jj, err := exec.LookPath("jj")
	if err != nil {
		return openedWorkspace{}, nil, fmt.Errorf("worker-shim: jj is not on PATH (%s); no jj to read the workspace with", os.Getenv("PATH"))
	}
	ctx, cancel := clock.WithTimeout(ctx, budget)
	started := time.Now()
	runIn := func(at string, args ...string) (string, error) {
		return workspace.RunCommand(ctx, start, budget, started, env, at, nil, args)
	}
	return openedWorkspace{dir: dir, jj: jj, runIn: runIn}, cancel, nil
}
