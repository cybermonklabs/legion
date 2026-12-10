package shim

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The commands the daemon asks this shim for: the working copy's adoption, answered in a
// goroutine of its own (answer), the context every such command runs on, which the shim ends at
// its own end and waits out before Run returns (endCommands, drainCommands), and the start of
// every command that runs in the role's workspace (openWorkspace). The workspace read is a
// command of this kind too and lives in workspace_work.go, and so is the start of a next change's
// working copy at its branch, in start_at_branch.go.

// answer runs one frame's answer — the adoption, the workspace read, the start at the branch — in
// a goroutine of its own, so the connection's reader never waits on the git and jj it starts, and
// counts it so that Run waits for it before it returns (drainCommands). Every one of them is
// dispatched from fromDaemon, which the reader calls one frame at a time, so a command is counted
// before the frame after it is read. Two counts are kept: commandRuns, which the drain waits on, and
// commandsInFlight, which says whether there is anything to wait for at all. The second is
// lowered first, so a count of 0 means every command has returned and nothing but the
// goroutines' own last line is left.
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
// The two readings the bound is built from are on two clocks, because they have to be: the wait
// itself is taken from the shim's own clock (s.clock, which a test drives step by step), and
// Clock hands out waits and has no reading of the time, so what the commands have already spent
// is read from this process's monotonic clock instead — as an offset from s.started, which keeps
// a wall clock stepped mid-stop from making that span negative, which would stretch this wait
// past the bound it means to give, or enormous, which would leave no wait at all.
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
// command in the directory it is given with the request's environment and within its budget, with
// stdin fed to it, and answers its trimmed standard output (workspace.RunCommand): the
// workspace's, or the adoption's, in the working copy of a task beside the issue's (adoptionDir).
// ctx is the request's command context, bounded by its budget, for work beside the commands runIn
// runs (workspace.ProvisionTask of a task's working copy).
type openedWorkspace struct {
	dir   string
	jj    string
	runIn func(dir string, stdin []byte, args ...string) (string, error)
	ctx   context.Context
}

// openWorkspace is the one start of every request a shim answers in its role's workspace: the
// read (readWorkspaceWork), the adoption (runAdoption) and the start at the branch
// (runStartAtBranch). The workspace is the one the shim's environment names in LEGION_WORKSPACE,
// which the runtime sets on every role, and the jj is the one of PATH, which the pane's or pod's
// own shell runs, since no runtime pins it on a pane or a pod. env is the environment the
// request's commands run with: the shim's own (s.cfg.Env) for the read and the start, and for the
// adoption that environment with the requested identity added (JJ_USER, JJ_EMAIL). The budget is a
// bound on the shim's command context (s.commands) rather than a context of its own, so the shim's
// own end ends the request's commands at once and a command that outlives the budget is still
// reported as a timeout. The caller calls done once its commands have run. verb is what the caller
// does to the workspace ("read", "adopt", "start"), which both refusals name: "no workspace to
// <verb>" for a shim with no LEGION_WORKSPACE, and "no jj to <verb> the workspace with" for a PATH
// with no jj.
func (s *shim) openWorkspace(verb string, env []string, budget time.Duration) (opened openedWorkspace, done context.CancelFunc, err error) {
	dir := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE")
	if dir == "" {
		return openedWorkspace{}, nil, fmt.Errorf("worker-shim: LEGION_WORKSPACE is not set; no workspace to %s", verb)
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return openedWorkspace{}, nil, fmt.Errorf("worker-shim: jj is not on PATH (%s); no jj to %s the workspace with", os.Getenv("PATH"), verb)
	}
	ctx, cancel := context.WithTimeout(s.commands, budget)
	started := time.Now()
	start := s.children.Starter()
	runIn := func(at string, stdin []byte, args ...string) (string, error) {
		return workspace.RunCommand(ctx, start, budget, started, env, at, stdin, args)
	}
	return openedWorkspace{dir: dir, jj: jj, runIn: runIn, ctx: ctx}, cancel, nil
}

// adopt answers `adopt-working-copy`, which fromDaemon hands it, with the adoption's outcome
// (runAdoption). A request the shim cannot act on is answered with the reason when it names an
// id to answer. The answer goes out as one line, so a refusal carries at most
// shimwire.MaxAnswerErrorBytes of its reason (shimwire.CutAnswerError): jj's standard error has no
// bound of its own.
func (s *shim) adopt(request shimwire.AdoptWorkingCopy) {
	result := shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			s.log.Printf("[worker-shim] refusing an adopt-working-copy frame: %v", err)
			return
		}
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else if err := s.runAdoption(request); err != nil {
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	}
	s.toDaemon(result)
}

// adoptionArgs is the adoption's change of an undescribed working copy, in the one adoption the
// daemon asks a role's shim to run before a phase task (runAdoption): its author becomes the
// identity in the command's environment, and only while it is undescribed — a described working
// copy is a previous phase's work and keeps its author.
func adoptionArgs(jj, dir string) []string {
	return []string{jj, "metaedit", "--update-author", "-r", `@ & description(exact:"")`, "-R", dir}
}

// describedArgs prints the working copy's commit id when it is described, and nothing otherwise.
func describedArgs(jj, dir string) []string {
	return []string{jj, "log", "-r", `@ ~ description(exact:"")`, "--no-graph", "-T", "commit_id", "-R", dir}
}

// runAdoption runs the adoption under the requested identity and budget, with PATH's jj
// (openWorkspace): the one the pane's own shell runs, since no runtime pins a jj on a pane or pod.
// It runs in the working copy adoptionDir names for the request's branch. Every role of a task
// shares its working copy, so a working copy the previous role left described (its pushed commit)
// is kept as it is, and the incoming role starts on a fresh one of its own (`jj new`): otherwise
// its work would land in the previous role's commit, authored by the previous role's App. One read
// decides which of the two changes the working copy needs, and only that one runs: `jj metaedit
// --update-author` on an undescribed @ (adoptionArgs), `jj new` on a described one. That read,
// like any jj command run without --ignore-working-copy, first snapshots the working copy. Both
// commands run in the working copy itself, never in the shim's own directory: jj reads the
// repository of the directory it runs in, whatever -R names, and migrates that repository's legacy
// configuration (workspace.RunCommand). A failure is answered in workspace.RunCommand's words,
// which name the command and its exit or its timeout, with jj's standard error: the daemon decides
// what a failed adoption means. A shim without LEGION_WORKSPACE was not started by a runtime, and
// refuses; a PATH without jj refuses naming jj and the PATH searched (openWorkspace).
//
// A reviewer whose review clone could not be provisioned (workspace.ReviewCloneErrorEnv) starts in
// what stands at its LEGION_WORKSPACE: an empty directory, or an old clone that jj may fail to
// adopt. The daemon sends no phase task whose adoption failed (internal/supervise's adopt), and it
// adopts before each send of a phase task, a task it sends again included. The note that tells the
// reviewer its clone could not be provisioned goes before its prompts (reviewCloneNote). So, with
// that variable set, an adoption in LEGION_WORKSPACE itself answers ok where it can adopt nothing,
// for the shim's whole life, and logs one line why. That clone is the reviewer's own, so an
// adoption that does nothing there harms no other role. With no .jj there, it runs no jj. Where its
// jj commands fail there, the line names the directory and jj's error, cut as the answer cuts it
// (shimwire.CutAnswerError). An adoption there that succeeds runs as any other. Every other failure
// is answered as above: with that variable unset, in a task's working copy, which other roles
// share, and before jj runs (openWorkspace, adoptionDir).
func (s *shim) runAdoption(request shimwire.AdoptWorkingCopy) error {
	env := append(slices.Clone(s.cfg.Env), "JJ_USER="+request.JJUser, "JJ_EMAIL="+request.JJEmail)
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	opened, done, err := s.openWorkspace("adopt", env, budget)
	if err != nil {
		return err
	}
	defer done()
	jj := opened.jj
	dir, err := s.adoptionDir(opened.ctx, budget, jj, opened.dir, request.Branch)
	if err != nil {
		return err
	}
	inFailedClone := dir == opened.dir && shimwire.EnvValue(s.cfg.Env, workspace.ReviewCloneErrorEnv) != ""
	if inFailedClone {
		if _, err := os.Lstat(filepath.Join(dir, ".jj")); errors.Is(err, fs.ErrNotExist) {
			s.log.Printf("[worker-shim] adopted nothing: %s holds no review clone to adopt in, since its provision failed, and the reviewer is told so with its first task", dir)
			return nil
		}
	}
	run := func(stdin []byte, args ...string) (string, error) { return opened.runIn(dir, stdin, args...) }
	described, err := run(nil, describedArgs(jj, dir)...)
	if err == nil {
		change := adoptionArgs(jj, dir)
		if described != "" {
			change = []string{jj, "new", "-R", dir}
		}
		_, err = run(nil, change...)
	}
	if err != nil && inFailedClone {
		s.log.Printf("[worker-shim] adopted nothing: the adoption in %s failed, and the reviewer is told with its first task that its review clone could not be provisioned: %q", dir, shimwire.CutAnswerError(err.Error()))
		return nil
	}
	return err
}

// adoptionDir is the working copy the adoption of branch runs in, derived from the role's
// workspace dir (LEGION_WORKSPACE) and the branch, never from a path the daemon sends: dir itself
// for "" — the frame of a daemon before the branch — and for the issue's own branch (so a reviewer
// keeps adopting its own clone for either), and the task's working copy beside the issue's own
// workspace otherwise (workspace.IssueWorkspace maps a reviewer's clone to its issue's workspace,
// so nothing is built on the reviewer's clone); a branch of another issue is refused. A task's
// working copy goes through workspace.ProvisionTask at every adoption, with the git and jj of
// PATH, started through the shim's guard as every child it waits for is (shim.children): it makes
// the working copy where it is not there, a workspace of the issue's clone on the task's branch as
// origin has it, and brings one that is there up to date, so a checkout that the adoption's budget
// or a stop of the shim cut short, which leaves a registered working copy with no file, is
// finished by the next adoption. The wait for the clone's lock and each command before the
// checkout hold the adoption's context and budget (ctx, budget); the checkout holds
// workspace.CheckoutTimeout under the shim's command context (s.commands), which ends with the
// shim, since a whole checkout outlives an adoption's budget. Such an adoption then fails at its
// next command, as the daemon, which waits for the budget, has read it, and the next adoption
// finds the working copy whole. Each task's working copy is warmed for CodeGraph as the issue's is
// (warmCodegraphOf).
func (s *shim) adoptionDir(ctx context.Context, budget time.Duration, jj, dir, branch string) (string, error) {
	if branch == "" {
		return dir, nil
	}
	issue := workspace.IssueWorkspace(dir)
	target, err := workspace.TaskDir(issue, branch)
	if err != nil {
		return "", fmt.Errorf("worker-shim: the working copy of %s: %w", branch, err)
	}
	if target == issue {
		return dir, nil
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("worker-shim: git is not on PATH (%s); no git to make the working copy of %s with", os.Getenv("PATH"), branch)
	}
	run := workspace.NewRunner(s.children.Starter(), budget, map[string]string{"git": git, "jj": jj})
	task, err := workspace.ProvisionTask(ctx, s.commands, run, issue, branch, func(line string) { s.log.Printf("[worker-shim] %s", line) })
	if err != nil {
		return "", fmt.Errorf("worker-shim: make the working copy of %s: %w", branch, err)
	}
	s.warmCodegraphOf(task.Dir)
	return task.Dir, nil
}
