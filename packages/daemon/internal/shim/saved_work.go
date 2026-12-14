package shim

import (
	"cmp"
	"context"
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
	opened, done, err := s.openWorkspace("save", s.cfg.Env, time.Duration(request.TimeoutMs)*time.Millisecond)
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

// restoreSaved puts the issue's own working copy and dir back on their saved work
// (workspace.RestoreSaved) where the launch asks for it (shimwire.RestoreSavedWorkEnv), once for
// each copy in this process: the adoption runs it before it changes the working copy, so the role
// is never handed a copy without its work. A copy is not asked again once it was restored or had
// nothing saved.
func (s *shim) restoreSaved(opened openedWorkspace, dir string) error {
	if shimwire.EnvValue(s.cfg.Env, shimwire.RestoreSavedWorkEnv) != "1" {
		return nil
	}
	issue := shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE")
	if issue == "" {
		return fmt.Errorf("worker-shim: LEGION_ISSUE is not set, so the saved work of %s cannot be named", dir)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("worker-shim: git is not on PATH (%s); no git to restore the saved work with", os.Getenv("PATH"))
	}
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	for _, copy := range []string{opened.dir, dir} {
		if s.restoredCopies[copy] {
			continue
		}
		restored, err := workspace.RestoreSaved(runIn, opened.jj, git, copy, issue)
		if err != nil {
			return fmt.Errorf("worker-shim: restore the saved work of %s: %w", copy, err)
		}
		if restored {
			s.log.Printf("[worker-shim] the working copy %s is back on its saved work", copy)
		}
		if s.restoredCopies == nil {
			s.restoredCopies = map[string]bool{}
		}
		s.restoredCopies[copy] = true
	}
	return nil
}

// restoreAtLaunchBudget bounds the restore of the issue's own working copy at launch, a fetch of
// its saved branch and a jj edit, which the agent's start waits on.
const restoreAtLaunchBudget = 2 * time.Minute

// DefaultRestoreBudget is Config.RestoreBudget's zero: with restoreAtLaunchBudget, it keeps a
// restoring launch under the six minutes a daemon gives a launch to register by default
// (worker_boot_timeout_seconds times worker_boot_registration_deadline_intervals), with the agent's
// own start besides.
const DefaultRestoreBudget = 3 * time.Minute

// restoreAtLaunch puts each working copy back on its saved work before the shim says hello and
// starts the agent (restoreSaved): a role that resumes still holding its phase task is sent no
// adoption, and must not work on a copy without its work. It runs once for the launch, whatever
// the stream's reconnects, and while the daemon still counts the launch as provisioning. The
// issue's own copy failing to come back ends the launch with the restore's failure, which the
// daemon reads as a failed launch; its saved branch stays on origin, and no save pushes over it
// (workspace.SaveWork). A task's copy that a save names is made again on its task's branch as its
// adoption makes it (adoptionDir), then put back, within Config.RestoreBudget, since a checkout's
// time follows the repository's size; a copy the budget does not reach, or whose restore fails,
// is left to its adoption, which asks again and answers the daemon with any failure.
func (s *shim) restoreAtLaunch() error {
	if shimwire.EnvValue(s.cfg.Env, shimwire.RestoreSavedWorkEnv) != "1" || shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE") == "" {
		return nil
	}
	opened, done, err := s.openWorkspace("restore", s.cfg.Env, restoreAtLaunchBudget)
	if err != nil {
		return err
	}
	defer done()
	if err := s.restoreSaved(opened, opened.dir); err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		s.log.Printf("[worker-shim] git is not on PATH (%s); the task copies' saved work waits for their adoptions", os.Getenv("PATH"))
		return nil
	}
	issue := shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE")
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
	copies, err := workspace.SavedCopies(runIn, opened.jj, git, opened.dir, issue)
	if err != nil {
		s.log.Printf("[worker-shim] list the saved working copies of %s: %v; their adoptions restore them", issue, err)
		return nil
	}
	budget := cmp.Or(s.cfg.RestoreBudget, DefaultRestoreBudget)
	tasks, cancel := context.WithTimeout(s.commands, budget)
	defer cancel()
	for _, copy := range copies {
		slug, task := strings.CutPrefix(copy, strings.ToLower(issue)+".")
		if !task {
			continue
		}
		if tasks.Err() != nil {
			s.log.Printf("[worker-shim] the launch's restore budget of %s is spent; the saved working copy %s waits for its adoption", budget, copy)
			continue
		}
		dir, err := s.adoptionDir(tasks, tasks, budget, opened.jj, opened.dir, claim.TaskBranch(issue, slug))
		if err == nil {
			err = s.restoreSaved(opened, dir)
		}
		if err != nil {
			s.log.Printf("[worker-shim] restore the saved working copy %s: %v; its adoption asks again", copy, err)
		}
	}
	return nil
}
