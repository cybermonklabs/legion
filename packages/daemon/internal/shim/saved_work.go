package shim

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// saveWorkspaceWork answers a `workspace-work` frame that asks for the save: it pushes each
// working copy's unsaved work to origin under the issue's saved refs (workspace.SaveWork) with the
// role's own environment, so with its git credential, and names each ref it pushed.
func (s *shim) saveWorkspaceWork(request shimwire.WorkspaceWork) {
	result, refused := shimwire.AnswerWorkspaceSave(request, func() (string, []shimwire.SavedRef, error) {
		return s.runSave(request)
	})
	if refused != nil {
		s.log.Printf("[worker-shim] refusing a workspace-work save frame: %v", refused)
		return
	}
	s.toDaemon(result)
}

func (s *shim) runSave(request shimwire.WorkspaceWork) (string, []shimwire.SavedRef, error) {
	opened, done, err := s.openWorkspace(time.Duration(request.TimeoutMs) * time.Millisecond)
	if err != nil {
		return "", nil, err
	}
	defer done()
	git, err := exec.LookPath("git")
	if err != nil {
		return "", nil, fmt.Errorf("worker-shim: git is not on PATH (%s); no git to save the workspace with", os.Getenv("PATH"))
	}
	runIn := func(dir string, args ...string) (string, error) { return opened.runIn(dir, nil, args...) }
	copies, err := workspace.SaveWork(runIn, opened.jj, git, opened.dir, request.Issue, request.MergedHeads)
	if err != nil {
		return "", nil, err
	}
	head, err := runIn(opened.dir, opened.jj, "log", "-R", opened.dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "commit_id")
	if err != nil {
		return "", nil, err
	}
	saved := make([]shimwire.SavedRef, len(copies))
	for i, copy := range copies {
		saved[i] = shimwire.SavedRef{Ref: copy.Ref, Commit: copy.Commit}
	}
	return head, saved, nil
}

func (s *shim) restoreCopy(opened openedWorkspace, git, issue, dir string) error {
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
	restored, err := workspace.RestoreSaved(runIn, opened.jj, git, dir, issue)
	if err != nil {
		return fmt.Errorf("worker-shim: restore the saved work of %s: %w", dir, err)
	}
	if restored {
		s.log.Printf("[worker-shim] the working copy %s is back on its saved work", dir)
	}
	return nil
}

// restoreAtLaunchBudget is the issue's own working copy's part of a launch's restore, a fetch of
// its saved branch and a jj edit; the launch's workspace commands are bounded by it and
// Config.RestoreBudget together.
const restoreAtLaunchBudget = 2 * time.Minute

// DefaultRestoreBudget is Config.RestoreBudget's zero: with restoreAtLaunchBudget, it keeps a
// restoring launch under the six minutes a daemon gives a launch to register by default
// (worker_boot_timeout_seconds times worker_boot_registration_deadline_intervals), with the agent's
// own start besides.
const DefaultRestoreBudget = 3 * time.Minute

// restoreAtLaunch puts the working copies of this launch's agent session back on their saved work
// before the shim says hello and starts the agent: a role that resumes mid-task must not work on a
// copy without its work. It runs once for the launch, whatever the stream's reconnects, and while
// the daemon still counts the launch as provisioning. The issue's own workspace, which holds no
// file and in which no session works, is restored into by nothing. Each saved copy of the session's
// own (workspace.AgentEnv), and each save the release before made of a branch's shared copy,
// <key> or <key>.<part>, is restored into the session's own copy of its branch, made again on that
// branch (workspace.ProvisionTask, as `legion working-copy` makes it), within
// Config.RestoreBudget, since a checkout's time follows the repository's size: a shared copy's
// save goes into the first session copy of its branch to be restored, and its branch is then
// deleted (workspace.RestoreSaved). A copy the budget does not reach, or whose restore fails, is
// put back by the role's own `legion working-copy` of that branch, which a role runs before it
// changes a file there. Another session's copies wait for that session's launch.
func (s *shim) restoreAtLaunch() error {
	if shimwire.EnvValue(s.cfg.Env, shimwire.RestoreSavedWorkEnv) != "1" || shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE") == "" {
		return nil
	}
	issue := shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE")
	if issue == "" {
		return errors.New("worker-shim: LEGION_ISSUE is not set, so the saved work of this launch cannot be named")
	}
	agent := shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv)
	if agent == "" {
		return nil
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("worker-shim: git is not on PATH (%s); no git to restore the saved work with", os.Getenv("PATH"))
	}
	budget := cmp.Or(s.cfg.RestoreBudget, DefaultRestoreBudget)
	opened, done, err := s.openWorkspace(restoreAtLaunchBudget + budget)
	if err != nil {
		return err
	}
	defer done()
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
	copies, err := workspace.SavedCopies(runIn, opened.jj, git, opened.dir, issue)
	if err != nil {
		s.log.Printf("[worker-shim] list the saved working copies of %s: %v; each task's `legion working-copy` restores its own", issue, err)
		return nil
	}
	tasks, cancel := context.WithTimeout(opened.ctx, budget)
	defer cancel()
	for _, copy := range copies {
		name, own := strings.CutSuffix(copy, ".agent."+agent)
		if !own && strings.Contains(copy, ".agent.") {
			continue
		}
		branch := claim.IssueBranch(issue)
		if slug, task := strings.CutPrefix(name, strings.ToLower(issue)+"."); task {
			branch = claim.TaskBranch(issue, slug)
		} else if name != strings.ToLower(issue) {
			continue
		}
		if tasks.Err() != nil {
			s.log.Printf("[worker-shim] the launch's restore budget of %s is spent; the saved working copy %s waits for its `legion working-copy`", budget, copy)
			continue
		}
		run := workspace.NewRunner(s.children.Starter(), budget, map[string]string{"git": git, "jj": opened.jj})
		made, err := workspace.ProvisionTask(tasks, tasks, run, opened.dir, branch, claim.Agent(agent), func(line string) { s.log.Printf("[worker-shim] %s", line) })
		if err == nil {
			err = s.restoreCopy(opened, git, issue, made.Dir)
		}
		if err != nil {
			s.log.Printf("[worker-shim] restore the saved working copy %s: %v; its `legion working-copy` asks again", copy, err)
		}
	}
	return nil
}

// holdSession takes the lease of the shim's agent session on its working copies
// (workspace.HoldSession) for the shim's life, before its restore and its agent make any copy, and
// returns the function that lets it go: the removal of the generation before of the same agent
// (removeOwnCopies) removes nothing while it is held, and one that is running is waited for, as
// long as the shim's ctx lasts. A shim told no workspace, issue or agent has no copies to lease. A
// lease it cannot take, where LEGION_WORKSPACE is no issue's workspace or is not there, is logged
// and the agent starts without it: that removal opens the same file and fails too, so it removes
// nothing. Only ctx's end during the wait ends the launch.
func (s *shim) holdSession(ctx context.Context) (func(), error) {
	dir, agent := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE"), shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv)
	if dir == "" || agent == "" {
		return func() {}, nil
	}
	held, err := workspace.HoldSession(ctx, dir, claim.Agent(agent), func(line string) { s.log.Printf("[worker-shim] %s", line) })
	if err != nil && ctx.Err() == nil {
		s.log.Printf("[worker-shim] hold no lease on the working copies of %s: %v; the agent starts without it", agent, err)
		return func() {}, nil
	}
	return held, err
}

// removeOwnCopies removes each working copy of the shim's agent session (workspace.AgentEnv)
// beside the issue's workspace that holds nothing origin does not hold, once its agent has exited
// and the shim has let go of its session lease (holdSession), so a tmux host keeps a session's
// copies only while the session runs or while a copy holds unpushed work, which the session's next
// launch finds as it was. A later session of the same agent that holds the lease keeps every copy
// (workspace.RemoveSessionCopies). The read snapshots each copy under its lock before it decides.
// A shim told no workspace, issue or agent has none to remove, and a failed removal is logged and
// leaves the copy for the issue's removal.
func (s *shim) removeOwnCopies() {
	dir, issue, agent := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE"), shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE"), shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv)
	if dir == "" || issue == "" || agent == "" {
		return
	}
	jj, jjErr := exec.LookPath("jj")
	git, gitErr := exec.LookPath("git")
	if err := errors.Join(jjErr, gitErr); err != nil {
		s.log.Printf("[worker-shim] the working copies of %s stay: %v", agent, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), workspace.CommandTimeout)
	defer cancel()
	run := workspace.NewRunner(s.children.Starter(), workspace.CommandTimeout, map[string]string{"git": git, "jj": jj})
	removed, err := workspace.RemoveSessionCopies(ctx, run, dir, issue, claim.Agent(agent), func(line string) { s.log.Printf("[worker-shim] %s", line) })
	for _, copy := range removed {
		s.log.Printf("[worker-shim] removed the working copy %s of %s, which held nothing unpushed", copy, agent)
	}
	if err != nil {
		s.log.Printf("[worker-shim] %v", err)
	}
}
