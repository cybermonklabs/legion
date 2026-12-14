package shim

import (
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

// restoreAtLaunchBudget bounds the launch's restore, a fetch of the saved branches and a jj
// import, which the agent's start waits on: a fetch that hangs must not hold the agent for good.
const restoreAtLaunchBudget = 10 * time.Minute

// restoreAtLaunch puts each working copy back on its saved work before the agent starts
// (restoreSaved): a role that resumes still holding its phase task is sent no adoption, and must
// not work on a copy without its work. A task's copy that a save names is made again on its task's
// branch as its adoption makes it (adoptionDir), then put back. A restore that fails here is
// logged, and the next adoption of that copy asks it again and answers the daemon with the
// failure.
func (s *shim) restoreAtLaunch() {
	if shimwire.EnvValue(s.cfg.Env, shimwire.RestoreSavedWorkEnv) != "1" {
		return
	}
	opened, done, err := s.openWorkspace("restore", s.cfg.Env, restoreAtLaunchBudget)
	if err != nil {
		s.log.Printf("[worker-shim] the restore of the saved work at launch did not run: %v", err)
		return
	}
	defer done()
	if err := s.restoreSaved(opened, opened.dir); err != nil {
		s.log.Printf("[worker-shim] %v; the next adoption asks again", err)
		return
	}
	git, err := exec.LookPath("git")
	if err != nil {
		s.log.Printf("[worker-shim] git is not on PATH (%s); the task copies' saved work waits for their adoptions", os.Getenv("PATH"))
		return
	}
	issue := shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE")
	runIn := func(at string, args ...string) (string, error) { return opened.runIn(at, nil, args...) }
	copies, err := workspace.SavedCopies(runIn, opened.jj, git, opened.dir, issue)
	if err != nil {
		s.log.Printf("[worker-shim] list the saved working copies of %s: %v; their adoptions restore them", issue, err)
		return
	}
	for _, copy := range copies {
		slug, task := strings.CutPrefix(copy, strings.ToLower(issue)+".")
		if !task {
			continue
		}
		dir, err := s.adoptionDir(opened.ctx, restoreAtLaunchBudget, opened.jj, opened.dir, claim.TaskBranch(issue, slug))
		if err == nil {
			err = s.restoreSaved(opened, dir)
		}
		if err != nil {
			s.log.Printf("[worker-shim] restore the saved working copy %s: %v; its adoption asks again", copy, err)
		}
	}
}
