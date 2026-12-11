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
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
// workspace's, or the adoption's, in the working copy of a task beside the issue's (adoptionDir)
// or a fix beside that task's. ctx is the request's command context, bounded by its budget, for
// work beside the commands runIn runs (workspace.ProvisionTask of a task's working copy).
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
// bound of its own. An adoption that ran answers the echo of each member it acted on: the fix's
// directory for fixFrom, and the commit the task's working copy moved to for moveTo.
func (s *shim) adopt(request shimwire.AdoptWorkingCopy) {
	result := shimwire.AdoptWorkingCopyResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			s.log.Printf("[worker-shim] refusing an adopt-working-copy frame: %v", err)
			return
		}
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else if fixDir, movedTo, err := s.runAdoption(request); err != nil {
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else {
		result.FixDir, result.MovedTo = fixDir, movedTo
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

// fixWorkArgs prints each commit of the fix's working copy at fix that holds work over fixFrom: a
// commit between fixFrom and the working copy, the working copy included, that changes something.
// It prints nothing where the working copy does not stand over fixFrom, or holds nothing over it.
// It is no --ignore-working-copy read, so it records the copy's last edits first.
func fixWorkArgs(jj, fix, fixFrom string) []string {
	return []string{jj, "log", "-r", fixFrom + "::@ ~ " + fixFrom + " ~ empty()", "--no-graph", "-T", `commit_id ++ "\n"`, "-R", fix}
}

// runAdoption runs the adoption under the requested identity and budget, with PATH's jj
// (openWorkspace): the one the pane's own shell runs, since no runtime pins a jj on a pane or pod.
// It runs in the working copy adoptionDir names for the request's branch. Every role of a task
// shares its working copy, so a working copy the previous role left described (its pushed commit)
// is kept as it is, and the incoming role starts on a fresh one of its own (`jj new`): otherwise
// its work would land in the previous role's commit, authored by the previous role's App. One read
// decides which of the two changes the working copy needs, and only that one runs: `jj metaedit
// --update-author` on an undescribed @ (adoptionArgs), `jj new` on a described one. That read, like
// any jj command run without --ignore-working-copy, first snapshots the working copy. Every command
// runs in the working copy it acts on, never in the shim's own directory: jj reads the repository
// of the directory it runs in, whatever -R names, and migrates that repository's legacy
// configuration (workspace.RunCommand). A failure is answered in workspace.RunCommand's words,
// which name the command and its exit or its timeout, with jj's standard error: the daemon decides
// what a failed adoption means. A shim without LEGION_WORKSPACE was not started by a runtime, and
// refuses; a PATH without jj refuses naming jj and the PATH searched (openWorkspace).
//
// A request may name two commits. With MoveTo, the task's working copy moves first: one read of
// the commit it stands on, and a `jj new` onto MoveTo only where that is another commit; the answer
// names MoveTo as moved to. With FixFrom, the adoption is of the fix's working copy, beside the
// task's (workspace.FixDir), in place of the task's: a jj workspace of the same clone added
// where none is there, on the head of the fix's own branch where the request names it (FixBranch)
// and origin holds it, and on FixFrom otherwise (fixStart). Either is read to the commit it names
// before anything is made at it, and the task's branch is fetched where the clone has not got that
// commit (startCommit); the copy the add made is read back, so an adoption answers the fix's
// directory only where the copy stands on the commit the fix was given.
//
// Where a copy is there, it is brought up to date, and one read (fixWorkArgs) asks whether it holds
// work of its own over FixFrom — a commit, or an edit the read itself records. A copy that holds
// work is resumed only where it is this fix's (fixOfCopy): the adoption before a fix's task runs
// again each time that task is sent again. A copy that holds the work of another fix of the task —
// one whose claim failed, say, leaving commits it never pushed — is not resumed: this fix starts on
// a fresh commit over FixFrom, as a copy with no work of its own does. The other fix's commits stay
// in the clone's store, which abandons none of them, under the ids the shim logs, but under no
// working copy and no bookmark: the pod's work read no longer counts them (workspace.WorkRevset),
// so a release of the pod does not keep them. Then the copy is bound to this fix (bindCopyToFix)
// and the adoption command runs there, so the fix's commits carry the role's identity. The answer
// names that directory.
// Every workspace of the clone shares its store, so a commit a step makes in the workspace is there
// in the fix's working copy by its id, and a rewrite made from the fix's working copy of a commit
// under the workspace's working copy leaves that working copy stale. So where the fix's working
// copy exists, every adoption that acts on the workspace brings it up to date first (`jj workspace
// update-stale`).
func (s *shim) runAdoption(request shimwire.AdoptWorkingCopy) (fixDir, movedTo string, err error) {
	env := append(slices.Clone(s.cfg.Env), "JJ_USER="+request.JJUser, "JJ_EMAIL="+request.JJEmail)
	budget := time.Duration(request.TimeoutMs) * time.Millisecond
	opened, done, err := s.openWorkspace("adopt", env, budget)
	if err != nil {
		return "", "", err
	}
	defer done()
	jj, runIn := opened.jj, opened.runIn
	dir, err := s.adoptionDir(opened.ctx, budget, jj, opened.dir, request.Branch)
	if err != nil {
		return "", "", err
	}
	run := func(stdin []byte, args ...string) (string, error) { return runIn(dir, stdin, args...) }
	fix := workspace.FixDir(dir)
	fixMade, err := workspace.HoldsJJ(fix)
	if err != nil {
		return "", "", err
	}
	if fixMade && (request.MoveTo != "" || request.FixFrom == "") {
		if _, err := run(nil, jj, "workspace", "update-stale", "-R", dir); err != nil {
			return "", "", err
		}
	}
	if request.MoveTo != "" {
		parent, err := run(nil, jj, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "-R", dir)
		if err != nil {
			return "", "", err
		}
		if parent != request.MoveTo {
			if _, err := run(nil, jj, "new", request.MoveTo, "-R", dir); err != nil {
				return "", "", err
			}
		}
		movedTo = request.MoveTo
	}
	if request.FixFrom != "" {
		if fixMade {
			if _, err := runIn(fix, nil, jj, "workspace", "update-stale", "-R", fix); err != nil {
				return "", "", err
			}
			at, err := startCommit(request, request.FixFrom, jj, fix, runIn)
			if err != nil {
				return "", "", err
			}
			work, err := runIn(fix, nil, fixWorkArgs(jj, fix, at)...)
			if err != nil {
				return "", "", err
			}
			bound, err := fixOfCopy(fix)
			if err != nil {
				return "", "", err
			}
			resumes := work != "" && boundToFix(bound, request.FixBranch)
			if work != "" && !resumes {
				s.log.Printf("[worker-shim] the working copy %s holds the work of %s, not of %s: its commits (%s) stay in the clone under no working copy or bookmark, so a release of the pod does not keep them, and this fix starts on a fresh commit over %s",
					fix, bound, request.FixBranch, strings.Join(strings.Fields(work), " "), at)
			}
			if !resumes {
				if _, err := runIn(fix, nil, jj, "new", at, "-R", fix); err != nil {
					return "", "", err
				}
			}
		} else {
			from, err := fixStart(request, dir, jj, run)
			if err != nil {
				return "", "", err
			}
			at, err := startCommit(request, from, jj, dir, runIn)
			if err != nil {
				return "", "", err
			}
			if _, err := run(nil, jj, "workspace", "add", "--name", filepath.Base(fix), "-r", at, fix, "-R", dir); err != nil {
				return "", "", err
			}
			made, err := runIn(fix, nil, jj, "log", "-r", "@-", "--no-graph", "--ignore-working-copy", "-T", "commit_id", "-R", fix)
			if err != nil {
				return "", "", err
			}
			if made != at {
				return "", "", fmt.Errorf("worker-shim: the fix's working copy %s stands on %s, and the fix starts at %s", fix, made, at)
			}
		}
		if err := bindCopyToFix(fix, request.FixBranch); err != nil {
			return "", "", err
		}
		if _, err := runIn(fix, nil, adoptionArgs(jj, fix)...); err != nil {
			return "", "", err
		}
		return fix, movedTo, nil
	}
	described, err := run(nil, describedArgs(jj, dir)...)
	if err != nil {
		return "", "", err
	}
	change := adoptionArgs(jj, dir)
	if described != "" {
		change = []string{jj, "new", "-R", dir}
	}
	if _, err := run(nil, change...); err != nil {
		return "", "", err
	}
	return "", movedTo, nil
}

// fixStart is the revision a fix's working copy is made at where the directory beside the
// workspace holds none: the head of the fix's own branch on origin where the request names that
// branch and origin holds it, so a fix that pushed its work at an update round finds it on the pod
// that replaced the round's, and FixFrom otherwise. One read of origin in the clone's git directory
// (`git ls-remote`, which answers an absent branch with no line and exit 0) decides, and only where
// it names a commit does a fetch of that one branch run, in the workspace, so the clone holds the
// branch's head as a remote bookmark. A track of that bookmark follows: a fetch leaves it
// untracked, and jj refuses to push a bookmark over a remote one it does not track and holds the
// commits of one immutable. Tracked, the branch is the fix's in this clone as it was in the pod
// that pushed it, so the fix's next push of it succeeds and the fix can rebase its own commits.
func fixStart(request shimwire.AdoptWorkingCopy, dir, jj string, run func(stdin []byte, args ...string) (string, error)) (string, error) {
	if request.FixBranch == "" {
		return request.FixFrom, nil
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("worker-shim: git is not on PATH (%s); no git to read the fix's branch %s with", os.Getenv("PATH"), request.FixBranch)
	}
	gitDir, err := workspace.GitDir(dir)
	if err != nil {
		return "", fmt.Errorf("worker-shim: %w", err)
	}
	pushed, err := run(nil, git, "--git-dir="+gitDir, "ls-remote", "origin", "refs/heads/"+request.FixBranch)
	if err != nil {
		return "", err
	}
	if pushed == "" {
		return request.FixFrom, nil
	}
	if _, err := run(nil, jj, "git", "fetch", "--remote", "origin", "--branch", request.FixBranch, "-R", dir); err != nil {
		return "", err
	}
	if _, err := run(nil, jj, "bookmark", "track", "exact:"+request.FixBranch, "--remote", "exact:origin", "-R", dir); err != nil {
		return "", err
	}
	return request.FixBranch + "@origin", nil
}

// startCommit is the commit rev names in the clone the working copy at dir is of, with the task's
// branch fetched where the clone has not got it. A fix starts at the head its check failed at
// (record.SuperviseRequest.FixFrom), which is the head GitHub recorded for the task's branch, and
// a pod's clone holds the branch as its last fetch left it: a person's push after that fetch
// gives the daemon a commit this clone has never had. Every command of the adoption that names
// such a commit fails, and `jj workspace add` fails after it has made the copy's directory and
// registered its workspace, so the fix's task is never sent and the next adoption finds a copy
// standing nowhere. One read says whether the clone has the commit; where it has not, one fetch
// of the task's branch, whose head that commit is or is under, brings it, and the read runs
// again. Branch names the task's actual branch. An older frame with no Branch used the issue's
// working copy, so only that frame derives the issue's branch from FixBranch (taskBranchOf).
// A request that names neither Branch nor a branch of a fix names no branch to fetch, so the
// read's own failure is the answer.
// Both reads ignore dir's working copy: they ask what the clone holds, and record nothing of the
// edits of the step or the fix whose copy dir is.
func startCommit(request shimwire.AdoptWorkingCopy, rev, jj, dir string, runIn func(dir string, stdin []byte, args ...string) (string, error)) (string, error) {
	read := func() (string, error) {
		return runIn(dir, nil, jj, "log", "-r", rev, "--no-graph", "--ignore-working-copy", "-T", "commit_id", "-R", dir)
	}
	at, err := read()
	if err == nil {
		return at, nil
	}
	branch := request.Branch
	if branch == "" {
		branch = taskBranchOf(request.FixBranch)
	}
	if branch == "" {
		return "", err
	}
	if _, err := runIn(dir, nil, jj, "git", "fetch", "--remote", "origin", "--branch", branch, "-R", dir); err != nil {
		return "", err
	}
	at, err = read()
	if err != nil {
		return "", fmt.Errorf("worker-shim: the fix starts at %s, which the clone has not got after a fetch of %s: %w", rev, branch, err)
	}
	return at, nil
}

// taskBranchOf is the issue branch used by an adoption frame sent before Branch existed.
// Such a frame adopts the issue's working copy (adoptionDir), never a task-specific copy.
// The task part of a beside-fix branch is not used to infer a task branch. It is "" for a name of
// any other form, the empty name of a request that names no branch of the fix among them.
func taskBranchOf(fixBranch string) string {
	issue, ok := claim.BesideBranchIssue(fixBranch)
	if !ok {
		return ""
	}
	return claim.IssueBranch(issue)
}

// fixCopyMark is the file that names the fix a working copy beside the workspace is of, under
// that copy's own `.jj` directory: jj keeps `.jj` out of the working copy's snapshot, so the name
// never reaches a commit the fix pushes, and the file goes when the copy does.
const fixCopyMark = "legion-fix"

// fixOfCopy is the fix the copy at fix is of, by the branch that is one fix's own name
// (bindCopyToFix), and "" where the copy names none: a copy made or adopted only by requests that
// named no branch of a fix, which bind nothing. Such a copy is taken as this fix's (boundToFix).
func fixOfCopy(fix string) (string, error) {
	named, err := os.ReadFile(filepath.Join(fix, ".jj", fixCopyMark))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("worker-shim: read the fix the working copy %s is of: %w", fix, err)
	}
	return strings.TrimSpace(string(named)), nil
}

// bindCopyToFix names branch as the fix the copy at fix is of, which the next adoption reads
// (fixOfCopy). A request that names no branch of a fix binds nothing and leaves what is there:
// every start and resume of a fix of a task names its branch (record.SuperviseRequest.FixBranch),
// and a request without one is a caller that has no fix to tell this copy from another's.
func bindCopyToFix(fix, branch string) error {
	if branch == "" {
		return nil
	}
	if err := os.WriteFile(filepath.Join(fix, ".jj", fixCopyMark), []byte(branch+"\n"), 0o600); err != nil {
		return fmt.Errorf("worker-shim: name the fix the working copy %s is of: %w", fix, err)
	}
	return nil
}

// boundToFix is whether a copy bound to bound is the copy of the fix whose branch is branch: its
// own, or one bound to no fix (fixOfCopy). A request with no branch of a fix takes the copy as it
// finds it.
func boundToFix(bound, branch string) bool { return bound == "" || branch == "" || bound == branch }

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
