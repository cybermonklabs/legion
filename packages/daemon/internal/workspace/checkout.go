package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

const checkoutMarkerFile = "legion-checkout"
const exactCheckoutCompleteFile = "legion-checkout-complete"
const exactCreationPendingSuffix = ".legion-exact-creation-pending"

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
	return workspaceRecordExists(dir, checkoutMarkerFile)
}

func workspaceRecordExists(dir, name string) (bool, error) {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return false, fmt.Errorf("read %s of workspace %s: %w", name, dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), name, filepath.Join(jj.Name(), name), unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s of workspace %s: %w", name, dir, err)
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

// The intent is beside the copy so it can be written before workspace add makes the directory.
func exactCreationPending(dir string) (bool, error) {
	parent := filepath.Dir(dir)
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, parent, parent)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	name := filepath.Base(dir) + exactCreationPendingSuffix
	mode, err := rolefile.ModeAt(fd, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !mode.IsRegular() {
		return false, fmt.Errorf("exact creation intent %s is not a regular file", filepath.Join(parent, name))
	}
	return true, nil
}

func setExactCreationPending(dir string, pending bool) error {
	parent := filepath.Dir(dir)
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, parent, parent)
	if !pending && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	directory := os.NewFile(uintptr(fd), parent)
	defer directory.Close()
	name := filepath.Base(dir) + exactCreationPendingSuffix
	if pending {
		return writeWorkspaceRecord(directory, name, "")
	}
	err = rolefile.Unlinkat(fd, name, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func clearExactCheckoutPending(dir string) error {
	if err := setExactCreationPending(dir, false); err != nil {
		return err
	}
	return removeCheckoutMarker(dir)
}

func resumeExactCheckout(ctx context.Context, run Runner, workspace Workspace) (bool, error) {
	marked, err := HasCheckoutMarker(workspace.Dir)
	if err != nil {
		return false, err
	}
	pending, err := exactCreationPending(workspace.Dir)
	if err != nil {
		return false, err
	}
	_, recorded, err := Created(workspace.Dir)
	if err != nil && !((marked || pending) && errors.Is(err, errInvalidCreationRecord)) {
		return false, err
	}
	if !marked && !pending {
		return false, nil
	}
	complete, err := workspaceRecordExists(workspace.Dir, exactCheckoutCompleteFile)
	if err != nil {
		return false, err
	}
	if !marked && pending && !complete {
		if err := writeCheckoutMarker(workspace.Dir); err != nil {
			return false, err
		}
	}
	if !recorded {
		if err := RecordCreated(workspace.Dir, time.Now()); err != nil {
			return false, err
		}
	}
	if complete || !pending {
		return false, clearExactCheckoutPending(workspace.Dir)
	}
	gitDir, skipped, err := exactCheckoutIndex(ctx, run, workspace)
	if err != nil {
		return false, err
	}
	patterns, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "sparse", "list", "--ignore-working-copy", "--color=never"})
	if err != nil {
		return false, err
	}
	if sparse := strings.TrimSpace(patterns.Stdout); sparse != "" {
		if sparse == "." && len(skipped) != 0 {
			// Jujutsu already wrote the files. Publish just the index flags so a retry cannot snapshot edits.
			paths := strings.Join(skipped, "\x00") + "\x00"
			if _, err := CacheGitStdin(ctx, run, gitDir, paths, "update-index", "--no-skip-worktree", "-z", "--stdin"); err != nil {
				return false, err
			}
		}
		return false, recordFinishedExactCheckout(workspace.Dir)
	}
	return true, nil
}

func exactCheckoutGitDir(ctx context.Context, run Runner, workspace Workspace) (string, error) {
	pointer, err := readGitdir(filepath.Join(workspace.Dir, ".git"))
	if err != nil {
		return "", err
	}
	target, _, err := gitPointerTarget(workspace.Dir, []byte(pointer))
	if err != nil {
		return "", err
	}
	owned, _, err := gitWorktreeEntries(workspace.Clone, workspace.Dir)
	if err != nil {
		return "", err
	}
	if !slices.Contains(owned, target) {
		return "", fmt.Errorf("workspace %s has no linked Git worktree at %s", workspace.Dir, target)
	}
	gitDir, err := filepath.EvalSymlinks(filepath.Join(workspace.Clone, ".git"))
	if err != nil {
		return "", err
	}
	result, err := CacheGit(ctx, run, target, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("open Git worktree %s: %w", workspace.Dir, err)
	}
	if common := strings.TrimSuffix(result.Stdout, "\n"); common != gitDir {
		return "", fmt.Errorf("Git worktree %s opened the common directory %q, expected %s", workspace.Dir, common, gitDir)
	}
	return target, nil
}

func exactCheckoutIndex(ctx context.Context, run Runner, workspace Workspace) (string, []string, error) {
	target, err := exactCheckoutGitDir(ctx, run, workspace)
	if err != nil {
		return "", nil, err
	}
	dir, err := rolefile.OpenDirectory(unix.AT_FDCWD, target, target)
	if err != nil {
		return "", nil, err
	}
	defer unix.Close(dir)
	if _, err := rolefile.ModeAt(dir, "index.lock"); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return "", nil, fmt.Errorf("cannot open Git index at %s: %w", filepath.Join(target, "index.lock"), err)
	}
	mode, err := rolefile.ModeAt(dir, "index")
	if err != nil {
		return "", nil, fmt.Errorf("cannot open Git index at %s: %w", target, err)
	}
	if !mode.IsRegular() {
		return "", nil, fmt.Errorf("Git index at %s is not a regular file", target)
	}
	result, err := CacheGit(ctx, run, target, "ls-files", "-t", "-z")
	if err != nil {
		return "", nil, err
	}
	var skipped []string
	for entry := range strings.SplitSeq(result.Stdout, "\x00") {
		if path, ok := strings.CutPrefix(entry, "S "); ok {
			skipped = append(skipped, path)
		}
	}
	return target, skipped, nil
}

func recordFinishedExactCheckout(dir string) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return err
	}
	defer jj.Close()
	if err := writeWorkspaceRecord(jj, exactCheckoutCompleteFile, ""); err != nil {
		return fmt.Errorf("record completed checkout of %s: %w", dir, err)
	}
	return clearExactCheckoutPending(dir)
}

func finishExactCheckout(ctx context.Context, run Runner, workspace Workspace, bound time.Duration, acquire func(context.Context) (func(), error)) error {
	if err := materializeCheckout(ctx, run, workspace, bound, acquire); err != nil {
		return err
	}
	_, skipped, err := exactCheckoutIndex(ctx, run, workspace)
	if err != nil {
		return err
	}
	if len(skipped) != 0 {
		return fmt.Errorf("the Git index of %s is still sparse after checkout", workspace.Dir)
	}
	return recordFinishedExactCheckout(workspace.Dir)
}

func finishCheckout(ctx context.Context, run Runner, workspace Workspace, bound time.Duration, acquire func(context.Context) (func(), error)) error {
	if err := materializeCheckout(ctx, run, workspace, bound, acquire); err != nil {
		return err
	}
	if err := removeCheckoutMarker(workspace.Dir); err != nil {
		return fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
	}
	return nil
}

func materializeCheckout(ctx context.Context, run Runner, workspace Workspace, bound time.Duration, acquire func(context.Context) (func(), error)) error {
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
