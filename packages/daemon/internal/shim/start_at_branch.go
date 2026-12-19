package shim

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// startAtBranch answers `start-at-branch`: the start of a next change's working copy at the issue's
// branch. The shim runs it in the workspace it works in (workspace.StartAtBranch), so one copy of
// the steps runs on every runtime. The daemon sends the frame through runtime.Runtime.StartAtBranch.
// A request the shim cannot act on is answered with the reason when it names an id to answer, and a
// refusal carries at most shimwire.MaxAnswerErrorBytes of its reason (shimwire.CutAnswerError), so
// the answer always fits one line.
func (s *shim) startAtBranch(request shimwire.StartAtBranch) {
	result := shimwire.StartAtBranchResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			s.log.Printf("[worker-shim] refusing a start-at-branch frame: %v", err)
			return
		}
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else if started, err := s.runStartAtBranch(request); err != nil {
		result.OK, result.Error = false, shimwire.CutAnswerError(err.Error())
	} else {
		result.Moved, result.From, result.At, result.BehindBase = started.Moved, started.From, started.At, started.BehindBase
	}
	s.toDaemon(result)
}

// runStartAtBranch runs the start in the workspace the shim's environment names in
// LEGION_WORKSPACE, with the jj of PATH and within the request's budget, as the adoption and the
// read do (openWorkspace). Its commands run with the shim's own environment, which is its role's,
// so its fetch uses the role's git credential, as a fetch the role runs itself does. A bookmark
// other than the issue's own branch is refused before any command runs, and before the workspace
// lock is taken (startsAtBranch). Its first jj command snapshots the working copy and its `jj new`
// writes it, so it holds the workspace lock from before its first jj command until its last one
// has ended (lockWorkspace), as the adoption and the read do: a snapshot that ran beside the
// adoption's change, with no lock of jj's between them, would commit an operation beside the
// change's and leave @'s change divergent (runAdoption). A start the lock's wait outlasts its
// budget for is refused, naming the lock and the wait. It runs only in that workspace, never in a
// task's working copy (startsAtBranch), so the workspace lock is the one lock it takes
// (workspace_lock.go).
func (s *shim) runStartAtBranch(request shimwire.StartAtBranch) (runtime.StartedAt, error) {
	opened, done, err := s.openWorkspace("start", s.cfg.Env, time.Duration(request.TimeoutMs)*time.Millisecond)
	if err != nil {
		return runtime.StartedAt{}, err
	}
	defer done()
	if err := startsAtBranch(opened.dir, request.Bookmark); err != nil {
		return runtime.StartedAt{}, err
	}
	unlock, err := s.lockWorkspace(opened, "start at the branch")
	if err != nil {
		return runtime.StartedAt{}, err
	}
	defer unlock()
	run := func(args ...string) (string, error) { return opened.run(nil, args...) }
	return workspace.StartAtBranch(run, opened.jj, opened.dir, request.Bookmark, request.Base, request.MergedHead)
}

// startsAtBranch is the rule of which branch the start at a branch (runStartAtBranch) may put the
// working copy the shim's LEGION_WORKSPACE names, dir, on, which it asks before any command runs:
// the issue's own branch, legion/<KEY>, alone. A task's branch has its own working copy beside dir,
// which the adoption makes (adoptionDir), and a branch of another issue is no branch of this
// shim's, so a start at either would put the issue's working copy on a branch that is not its own.
// The issue's key is read from dir, which workspace.Location names for the key lower-cased.
// claim.BranchIssue reads a task's branch as its issue's too, so the branch must also be that
// issue's own (claim.IssueBranch).
func startsAtBranch(dir, branch string) error {
	if issue, ok := claim.BranchIssue(branch); ok && branch == claim.IssueBranch(issue) && strings.ToLower(issue) == filepath.Base(dir) {
		return nil
	}
	return fmt.Errorf("worker-shim: refusing to start the working copy at branch %s: this shim starts only its issue's own branch, in the working copy %s", branch, dir)
}
