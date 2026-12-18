package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// checkoutMarkerFile is the marker createWorkspace writes inside a workspace's `.jj` directory
// right after its `jj workspace add` succeeds, with no file yet, before it records the workspace's
// creation time and, for an issue GitHub has no branch of, sets its bookmark. It stays until a `jj
// sparse reset` into the workspace succeeds and Provision or ProvisionTask removes it
// (finishCheckout). While it exists beside an empty sparse-pattern set, the next provision knows
// the provision that added the workspace stopped somewhere from that add to its checkout's end, so
// it removes the workspace (resetUnfinishedWorkspace, step workspace-reset) and adds it again from
// nothing. Without the marker, a workspace whose sparse patterns an agent cleared keeps its
// untracked files.
//
// A stop between the checkout's end and the marker's removal leaves the marker on a whole
// workspace, which no role may start in while the marker is there, or an agent's later sparse
// clear would read as a stopped checkout: Provision and ProvisionTask remove it from a workspace
// CheckedOut finds whole (prepareCheckoutMarker), an issue pod runs Provision at every start, a
// task's working copy runs ProvisionTask at every adoption, and a tmux launch sends a whole
// workspace that still carries the marker through Provision (HasCheckoutMarker; the daemon's
// outbox.unprovisioned) before its pane starts.
const checkoutMarkerFile = "legion-checkout"

func writeCheckoutMarker(dir string) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("write checkout marker of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), checkoutMarkerFile, filepath.Join(jj.Name(), checkoutMarkerFile), unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("write checkout marker of workspace %s: %w", dir, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write checkout marker of workspace %s: %w", dir, err)
	}
	return nil
}

func HasCheckoutMarker(dir string) (bool, error) {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return false, fmt.Errorf("read checkout marker of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), checkoutMarkerFile, filepath.Join(jj.Name(), checkoutMarkerFile), unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read checkout marker of workspace %s: %w", dir, err)
	}
	file.Close()
	return true, nil
}

func removeCheckoutMarker(dir string) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("remove checkout marker of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	if err := rolefile.Unlinkat(int(jj.Fd()), checkoutMarkerFile, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove checkout marker of workspace %s: %w", dir, &fs.PathError{
			Op:   "unlinkat",
			Path: filepath.Join(jj.Name(), checkoutMarkerFile),
			Err:  err,
		})
	}
	return nil
}

// resetUnfinishedWorkspace takes away the workspace Provision or ProvisionTask found marked
// (checkoutMarkerFile) with no sparse pattern (prepareCheckoutMarker), under the store lock for
// Provision and the clone's lock (CloneLock) for ProvisionTask, so the provision adds it again
// from nothing (createWorkspace). The provision that added it stopped
// somewhere from its `jj workspace add` to its checkout's end, and no role starts in a workspace
// before its provision returns, nor in a whole one before a provision has removed a marker left
// there, so nothing there is anyone's work: the directory holds at most what a cut-short checkout
// wrote, and the shared clone the
// workspace's registration, its empty working-copy commit and, for an issue GitHub had no branch
// of, the bookmark that provision set on that commit. The steps are the ones Remove takes under
// the store lock, without its abandon of the workspace's own commits (a marked workspace has none
// but that empty commit, which the forget abandons) and with the deletion of the issue's bookmark
// from the working-copy commit:
//   - Where the issue's bookmark is on the workspace's working-copy commit, it is deleted, so the
//     workspace added again starts where a first provision starts: at the default branch, with the
//     bookmark on its new working-copy commit, or at origin's branch where GitHub has made one
//     since. Left there, the bookmark would start the new workspace on top of the old empty commit,
//     which has no description, so jj would refuse every push of the issue's branch. The deletion
//     goes before the rename, so a kill between them leaves a marked workspace that the next
//     provision resets again.
//   - The directory is renamed aside (removingPath), in one atomic rename. Provision cleared that
//     path before taking the store lock, and ProvisionTask before taking the clone's lock
//     (clearStaleAside), so the rename finds nothing there.
//   - The workspace is forgotten in the shared clone, which abandons its working-copy commit, empty,
//     undescribed and carrying no bookmark.
//   - Its git worktree entry, which jj's forget leaves for a directory already gone, is removed.
//
// The directory renamed aside is not deleted here. That delete's time follows what the checkout
// wrote, and it touches nothing of the clone's, so Provision runs it once it has let the store
// lock go and ProvisionTask once it has let the clone's lock go (deleteResetAside, step
// workspace-delete), as Remove does, and the provisions and removals of the repository's other
// issues do not wait for it. A stop anywhere after the rename and before that delete ends leaves
// the directory aside, which the next provision deletes before it takes the store lock or the
// clone's lock (clearStaleAside, step workspace-delete too). A stop
// before the registration after this reset ended leaves no workspace at its own path, which the
// next provision adds again, createWorkspace forgetting it first where
// it is still registered; a stop after it leaves the new workspace marked, which the next provision
// resets again.
func resetUnfinishedWorkspace(ctx context.Context, run Runner, workspace Workspace) error {
	cloneDir, workspaceName := workspace.Clone, filepath.Base(workspace.Dir)
	registered, err := workspaceRegistered(ctx, run, cloneDir, workspaceName)
	if err != nil {
		return err
	}
	if registered {
		onWorkingCopy, err := runCheckedOnClone(ctx, run, cloneDir, "log", "-r", workspaceName+"@ & bookmarks("+exactName(workspace.Bookmark)+")", "--no-graph", "-T", `commit_id ++ "\n"`)
		if err != nil {
			return err
		}
		if len(nonEmptyLines(onWorkingCopy.Stdout)) > 0 {
			if _, err := runCheckedOnClone(ctx, run, cloneDir, "bookmark", "delete", exactName(workspace.Bookmark)); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(workspace.Dir, removingPath(workspace.Dir)); err != nil {
		return fmt.Errorf("reset workspace %s: rename it aside before removing it: %w", workspace.Dir, err)
	}
	if registered {
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "workspace", "forget", workspaceName); err != nil {
			return err
		}
	}
	return removeGitWorktree(cloneDir, workspace.Dir)
}

// prepareCheckoutMarker inspects an existing workspace's checkout state for Provision, under the
// store lock, and for ProvisionTask, under the clone's lock: a whole workspace (CheckedOut) has
// any leftover marker removed; an unfinished workspace carrying checkoutMarkerFile is reset via
// resetUnfinishedWorkspace so the caller re-creates it from nothing and later deletes its aside
// directory. It returns whether the workspace still needs a checkout, whether it was reset
// (so it no longer exists at its path and its aside directory awaits deletion), and any error.
// steps, when not nil, records the "checkout-check" and "workspace-reset" steps (StepsOf).
func prepareCheckoutMarker(ctx context.Context, run Runner, workspace Workspace, exists bool, steps Steps) (needCheckout, reset bool, err error) {
	if !exists {
		return true, false, nil
	}
	steps = StepsOf(steps)
	steps.Begin("checkout-check")
	whole, err := CheckedOut(ctx, run, workspace)
	if err != nil {
		return false, false, err
	}
	if whole {
		// A crash between the checkout's end and the marker's removal can leave the marker
		// behind on a finished workspace; remove it so it never marks a later sparse clear. A
		// tmux launch sends such a workspace here before its pane starts (the daemon's
		// outbox.unprovisioned), as an issue pod's start does every workspace.
		if err := removeCheckoutMarker(workspace.Dir); err != nil {
			return false, false, err
		}
		return false, false, nil
	}
	marked, err := HasCheckoutMarker(workspace.Dir)
	if err != nil {
		return false, false, err
	}
	if marked {
		steps.Begin("workspace-reset")
		if err := resetUnfinishedWorkspace(ctx, run, workspace); err != nil {
			return false, false, err
		}
	}
	return true, marked, nil
}

// noFilePattern is the one sparse pattern of the issue's own workspace: `.git`, which no git tree
// can hold, so the workspace holds no file of the tree and still holds a pattern, which is what
// CheckedOut reads as a finished checkout. No agent session works in the issue's workspace, each
// working in a copy of its own (copyLocation), so writing its tree, which took nine minutes for
// the largest repository in an issue pod (CheckoutTimeout), would be spent on nobody.
const noFilePattern = ".git"

// finishCheckout checks workspace out within bound and removes its checkout marker once the
// checkout succeeds: the one checkout step Provision and ProvisionTask share once they have let go
// the store lock and the clone's lock respectively. whole is a copy an agent session works in,
// which `jj sparse reset` gives the whole tree; the issue's own workspace takes noFilePattern alone
// (`jj sparse set --clear --add .git`). acquire, when non-nil, acquires and returns the release
// function for a checkout place around that command alone.
func finishCheckout(ctx context.Context, run Runner, workspace Workspace, bound time.Duration, acquire func(context.Context) (func(), error), whole bool) error {
	var release func()
	if acquire != nil {
		var err error
		release, err = acquire(ctx)
		if err != nil {
			return fmt.Errorf("check out workspace %s: wait for a checkout's place: %w", workspace.Dir, err)
		}
	}
	command := []string{"jj", "sparse", "reset"}
	if !whole {
		command = []string{"jj", "sparse", "set", "--clear", "--add", noFilePattern}
	}
	_, err := runCheckedInWithin(ctx, run, workspace, bound, command)
	if release != nil {
		release()
	}
	if err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	// A workspace that carried no marker (an agent cleared its patterns) has none to remove,
	// which removeCheckoutMarker takes as done.
	if err := removeCheckoutMarker(workspace.Dir); err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	return nil
}

// clearStaleAside deletes any removal-in-progress directory left at removingPath(dir) by an
// interrupted reset or Remove before Provision takes the store lock or ProvisionTask the clone's
// lock. It uses Lstat so a symlink left at the aside path is found and removed rather than
// followed. steps, when not nil, begins the "workspace-delete" step when an aside directory is
// present (StepsOf).
func clearStaleAside(dir string, steps Steps) error {
	aside := removingPath(dir)
	if _, err := os.Lstat(aside); err == nil {
		StepsOf(steps).Begin("workspace-delete")
		if err := rolefile.RemoveTree(aside); err != nil {
			return fmt.Errorf("provision workspace %s: clear a stale removal-in-progress directory: %w", dir, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("provision workspace %s: read whether a removal-in-progress directory is there: %w", dir, err)
	}
	return nil
}

// deleteResetAside deletes the directory resetUnfinishedWorkspace renamed aside for dir once
// Provision has let the store lock go or ProvisionTask the clone's lock, so the space it held is
// free before the checkout writes the new tree. steps, when not nil, begins the "workspace-delete"
// step (StepsOf).
func deleteResetAside(dir string, steps Steps) error {
	StepsOf(steps).Begin("workspace-delete")
	if err := rolefile.RemoveTree(removingPath(dir)); err != nil {
		return fmt.Errorf("reset workspace %s: remove its directory: %w", dir, err)
	}
	return nil
}
