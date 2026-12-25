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

func resumeExactCheckout(ctx context.Context, run Runner, workspace Workspace) (bool, error) {
	marked, err := HasCheckoutMarker(workspace.Dir)
	if err != nil {
		return false, err
	}
	_, recorded, err := Created(workspace.Dir)
	if err != nil || recorded && !marked {
		return false, err
	}
	whole, err := CheckedOut(ctx, run, workspace)
	if err != nil {
		return false, err
	}
	if whole {
		if marked {
			return false, removeCheckoutMarker(workspace.Dir)
		}
		return false, nil
	}
	if !marked {
		if err := writeCheckoutMarker(workspace.Dir); err != nil {
			return false, err
		}
	}
	if !recorded {
		return true, RecordCreated(workspace.Dir, time.Now())
	}
	return true, nil
}

func finishCheckout(ctx context.Context, run Runner, workspace Workspace, bound time.Duration, acquire func(context.Context) (func(), error)) error {
	var release func()
	if acquire != nil {
		var err error
		release, err = acquire(ctx)
		if err != nil {
			return fmt.Errorf("check out workspace %s: wait for a checkout's place: %w", workspace.Dir, err)
		}
	}
	_, err := runCheckedInWithin(ctx, run, workspace, bound, []string{"jj", "sparse", "reset"})
	if release != nil {
		release()
	}
	if err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	if err := removeCheckoutMarker(workspace.Dir); err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	return nil
}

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

func deleteResetAside(dir string, steps Steps) error {
	StepsOf(steps).Begin("workspace-delete")
	if err := rolefile.RemoveTree(removingPath(dir)); err != nil {
		return fmt.Errorf("reset workspace %s: remove its directory: %w", dir, err)
	}
	return nil
}
