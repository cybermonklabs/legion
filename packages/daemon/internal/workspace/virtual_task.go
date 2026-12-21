package workspace

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// The shim runs inside a role's mount namespace, where the admin socket is hidden.
// Only the record socket can mount a task there; slave propagation brings that mount in.
func provisionVirtualTask(ctx context.Context, run Runner, task Workspace, log func(string)) (Workspace, error) {
	if _, err := guardWorkspace(task.Dir, task.Clone, false); err != nil {
		return Workspace{}, err
	}
	if cloned, err := pathExists(filepath.Join(task.Clone, ".jj")); err != nil {
		return Workspace{}, err
	} else if !cloned {
		return Workspace{}, fmt.Errorf("the shared clone %s is not there", task.Clone)
	}
	unlock, err := lockTaskCopy(ctx, task.Dir, log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlock()
	present, err := pathExists(filepath.Join(task.Dir, ".jj"))
	if err != nil {
		return Workspace{}, err
	}
	if present {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}
	lock := CloneLock(task.Clone)
	if err := lock.LockContext(ctx); err != nil {
		return Workspace{}, err
	}
	defer lock.Unlock()
	registered, err := workspaceRegistered(ctx, run, task.Clone, filepath.Base(task.Dir))
	if err != nil {
		return Workspace{}, err
	}
	if present && registered {
		return task, nil
	}
	if _, err := runCheckedOnClone(ctx, run, task.Clone, "git", "fetch", "--branch", exactName(task.Bookmark)); err != nil {
		return Workspace{}, err
	}
	rows, err := readBookmark(ctx, run, task, task.Bookmark)
	if err != nil {
		return Workspace{}, err
	}
	if rows.local.conflict || rows.origin.conflict {
		return Workspace{}, conflictRefusal(task, rows.local, rows.origin)
	}
	var revision string
	switch {
	case rows.local.present:
		revision = rows.local.added[0]
	case rows.origin.present && !rows.origin.tracked:
		revision = rows.origin.added[0]
	default:
		return Workspace{}, fmt.Errorf("task branch %s has no usable bookmark in %s; restore its local bookmark or cancel its local deletion before provisioning", task.Bookmark, task.Clone)
	}
	// The clone holds the complete commit history. A non-unique fork is refused rather than
	// choosing a lower tree arbitrarily; the caller keeps the task unprovisioned.
	result, err := runCheckedOnClone(ctx, run, task.Clone, "log", "-r", "heads(::"+byCommitID(revision)+" & ::trunk())", "--no-graph", "-T", `commit_id ++ "\n"`)
	if err != nil {
		return Workspace{}, err
	}
	forks := nonEmptyLines(result.Stdout)
	if len(forks) != 1 {
		return Workspace{}, fmt.Errorf("task branch %s has no unique fork point: %v", task.Bookmark, forks)
	}
	base := strings.TrimSpace(forks[0])
	commit, err := hex.DecodeString(base)
	if err != nil || len(commit) != 20 {
		return Workspace{}, fmt.Errorf("task fork point %q is no 40-hex commit id", base)
	}
	_, part, _ := claim.BranchTask(task.Bookmark)
	vws := vwsclient.New(taskVWSRunDir)
	if !present {
		mounted, err := vws.MountTaskCopy(ctx, &vwsv1.MountTaskCopyRequest{Part: part, CommitId: commit})
		if err != nil {
			return Workspace{}, err
		}
		if mounted.WorkspacePath != task.Dir {
			return Workspace{}, fmt.Errorf("vwsd mounted task %s at %s, want %s", part, mounted.WorkspacePath, task.Dir)
		}
		log(fmt.Sprintf("virtual task copy mounted part=%s base=%s workspace=%s", part, base, task.Dir))
	} else {
		if err := rolefile.RemoveTree(filepath.Join(task.Dir, ".jj")); err != nil {
			return Workspace{}, err
		}
	}
	if err := addWorkspace(ctx, run, task, log, &virtualCopy{base: base, record: vws.RecordSocket()}); err != nil {
		// A failed registration must not leave a mount that refuses the next adoption.
		cleanup := vws.UnmountTaskCopy(ctx, &vwsv1.UnmountTaskCopyRequest{Part: part})
		return Workspace{}, errors.Join(err, cleanup)
	}
	return task, nil
}
