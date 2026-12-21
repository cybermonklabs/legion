package shim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The commands the daemon asks this shim for: the workspace read (workspace_work.go), answered in
// a goroutine of its own (answer), the context every such command runs on, which the shim ends at
// its own end and waits out before Run returns (endCommands, drainCommands), and the start of
// every command that runs in the role's workspace (openWorkspace).

// answer runs one frame's answer — the workspace read — in a goroutine of its own, so the
// connection's reader never waits on the jj it starts, and counts it so that Run waits for it
// before it returns (drainCommands). Every one of them is dispatched from fromDaemon, which the
// reader calls one frame at a time, so a command is counted before the frame after it is read. Two
// counts are kept: commandRuns, which the drain waits on, and commandsInFlight, which says whether
// there is anything to wait for at all. The second is lowered first, so a count of 0 means every
// command has returned and nothing but the goroutines' own last line is left.
func (s *shim) answer(command func()) {
	s.commandsInFlight.Add(1)
	s.commandRuns.Add(1)
	go func() {
		defer s.commandRuns.Done()
		defer s.commandsInFlight.Add(-1)
		command()
	}()
}

// endCommands ends the context every command the daemon asked for runs on, and keeps when it did
// (commandsEnded), which is where drainCommands' bound starts. It runs at each of the shim's
// three ends — the context Run was given, the agent's SIGTERM (terminate) and the shim's own loop
// — and at the head of the drain, so the drain always has that reading; the first call is the one
// that counts, and the rest cancel an already cancelled context.
func (s *shim) endCommands() {
	s.commandsEnded.CompareAndSwap(0, int64(time.Since(s.started)))
	s.cancelCommands()
}

// sinceCommandsEnded is how long the commands the daemon asked for have been ended for, read on
// this process's monotonic clock as the difference of two offsets from s.started
// (commandsEnded). It answers 0 before endCommands has run.
func (s *shim) sinceCommandsEnded() time.Duration {
	if ended := s.commandsEnded.Load(); ended != 0 {
		return time.Since(s.started) - time.Duration(ended)
	}
	return 0
}

// drainCommands waits for the commands the daemon asked for (answer) to return before Run does,
// once the context their budgets are built on has ended: terminate ends it at the agent's SIGTERM
// and the loop's own end ends it too, so every one of those commands is already being stopped when
// this wait begins. What it keeps alive meanwhile is this process, which is what sends that stop:
// procgroup gives each command's whole group a SIGTERM, a grace in which a git that handles it
// removes the lock files it holds, and a SIGKILL for whatever outlived the grace
// (internal/procgroup), and none of that runs once the shim has exited.
//
// A drain with nothing in flight waits for nothing and takes no wait on the shim's clock at all.
// commandsInFlight is 0 once every command answered has returned, which is the ordinary end of
// the daemon's `shutdown`: the commands are ended at the agent's SIGTERM and the agent then has
// its whole grace, so an agent that spends the stop span below inside that grace leaves this
// drain a bound of 0 as well. A drain that took its select whatever that count read would then be
// choosing between a timer of 0 that has already fired and a goroutine that has not yet closed its
// channel. Such a select takes the timer: the pane's last lines would say that a command the
// daemon asked for is still running, seconds after it returned, which is the line a person reads
// while diagnosing that very stop. A shim that answered no such frame has nothing in flight either.
//
// The wait is bounded by that stop's own span, the stop's grace (procgroup.StopGraceNow) plus the
// WaitDelay exec then waits for anything still holding the command's pipes (procgroup.WaitDelayNow)
// — counted from
// the moment the commands were ended, not from here. On the daemon's `shutdown` those are not the
// same moment: terminate ends the commands and then the agent has its whole grace, which this wait
// would otherwise follow with a span the command has already spent. Counting the difference into
// MinStopGrace instead would raise the smallest `worker_stop_timeout_seconds` the daemon accepts
// (internal/config refuses one under it, and its refusal names the number), which is a change to
// which deployments are accepted and not this wait's to make. A command still running past the
// bound has escaped its group — a descendant of its own that called setsid, which neither signal
// reaches — so no further waiting would end it: it is logged and left, and the shim's exit reaches
// the daemon rather than being held past the stop grace at which the launcher kills it.
//
// The two readings the bound is built from are on two clocks: the wait itself is taken from the
// shim's own clock (s.clock, which a test drives step by step), and what the commands have already
// spent is read from this process's monotonic clock — as an offset from s.started, which keeps a
// wall clock stepped mid-stop from making that span negative, which would stretch this wait past
// the bound it means to give, or enormous, which would leave no wait at all. A test's clock moves
// only when the test moves it, so its reading (Clock.Now, which the redial log uses) would count
// the test's steps and not the real time the commands' stop has spent.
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

// openedWorkspace is what one request of the daemon's runs its commands with in the workspace
// its role works in (openWorkspace): the workspace, the jj of PATH, and runIn, which runs one
// command in the directory it is given with the shim's own environment and within the request's
// budget, with stdin fed to it, and answers its trimmed standard output (workspace.RunCommand).
// ctx is the request's command context, bounded by its budget, for work beside the commands runIn
// runs (workspace.ProvisionTask of a task's working copy).
type openedWorkspace struct {
	dir   string
	jj    string
	runIn func(dir string, stdin []byte, args ...string) (string, error)
	ctx   context.Context
}

// openWorkspace starts the request a shim answers in its role's workspace, the read
// (readWorkspaceWork). The workspace is the one the shim's environment names in LEGION_WORKSPACE,
// which the runtime sets on every role, and the jj is the one of PATH, which the pane's or pod's
// own shell runs, since no runtime pins it on a pane or a pod. The request's commands run with the
// shim's own environment (s.cfg.Env). The budget is a bound on the shim's command context
// (s.commands) rather than a context of its own, so the shim's own end ends the request's commands
// at once and a command that outlives the budget is still reported as a timeout. The caller calls
// done once its commands have run.
func (s *shim) openWorkspace(budget time.Duration) (opened openedWorkspace, done context.CancelFunc, err error) {
	dir := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE")
	if dir == "" {
		return openedWorkspace{}, nil, errors.New("worker-shim: LEGION_WORKSPACE is not set; no workspace to read")
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return openedWorkspace{}, nil, fmt.Errorf("worker-shim: jj is not on PATH (%s); no jj to read the workspace with", os.Getenv("PATH"))
	}
	ctx, cancel := s.clock.WithTimeout(s.commands, budget)
	started := time.Now()
	start := s.children.Starter()
	runIn := func(at string, stdin []byte, args ...string) (string, error) {
		return workspace.RunCommand(ctx, start, budget, started, s.cfg.Env, at, stdin, args)
	}
	return openedWorkspace{dir: dir, jj: jj, runIn: runIn, ctx: ctx}, cancel, nil
}
