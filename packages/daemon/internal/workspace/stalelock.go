package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

func GitLocksOf(workspace Workspace) (locks []string, unswept error, err error) {
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return nil, nil, err
	}
	own, unswept, err := gitWorktreeEntries(workspace.Clone, workspace.Dir)
	if err != nil {
		return nil, nil, err
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	skip := filepath.Join(gitDir, "worktrees")
	for _, dir := range append([]string{gitDir}, own...) {
		err := walkLocks(dir, skip, func(path string, _ fs.DirEntry) error {
			locks = append(locks, path)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	left, err := leftAtTop(gitDir, "packed-refs.new")
	if err != nil {
		return nil, nil, err
	}
	if left != "" {
		locks = append(locks, left)
	}
	return locks, unswept, nil
}

func RemoveStaleGitLocks(workspace Workspace, now time.Time, log func(string)) error {
	locks, unswept, err := GitLocksOf(workspace)
	if err != nil {
		return err
	}
	why := "no container of the issue's pod has started, and no other pod mounts its volume"
	for _, path := range locks {
		if err := removeStaleLock(path, now, log, why); err != nil {
			return err
		}
	}
	if unswept != nil {
		if _, err := os.Lstat(workspace.Dir); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		log(fmt.Sprintf("swept only the git directory of the workspace %s's clone: %v", workspace.Dir, unswept))
	}
	return nil
}

func PackRefsCommand(workspace Workspace) (args, env []string, dir string, err error) {
	gitDir, err := guardPackClone(workspace)
	if err != nil {
		return nil, nil, "", err
	}
	args = []string{"--git-dir=" + gitDir, "--no-pager", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.sharedRepository=false", "-c", "core.packedRefsTimeout=1000", "-c", "core.filesRefLockTimeout=100", "pack-refs", "--include", "refs/jj/*"}
	return args, slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1"}), workspace.Clone, nil
}

const PackKeepFile = ".keep"

func KeepPackDirectories(workspace Workspace) error {
	gitDir, err := guardPackClone(workspace)
	if err != nil {
		return err
	}
	failed := func(err error) error {
		if errors.As(err, new(*fs.PathError)) {
			return fmt.Errorf("keep the refs directories of %s: %w", workspace.Clone, err)
		}
		return fmt.Errorf("refusing to keep the refs directories of %s: %w", workspace.Clone, err)
	}
	dir, err := rolefile.OpenDirectory(unix.AT_FDCWD, gitDir, gitDir)
	if err != nil {
		return failed(err)
	}
	path := gitDir
	for _, name := range []string{"refs", "jj", "keep"} {
		path = filepath.Join(path, name)
		next, err := rolefile.OpenDirectory(dir, name, path)
		if errors.Is(err, fs.ErrNotExist) {
			if err := unix.Mkdirat(dir, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(dir)
				return failed(&fs.PathError{Op: "mkdir", Path: path, Err: err})
			}
			next, err = rolefile.OpenDirectory(dir, name, path)
		}
		_ = unix.Close(dir)
		if err != nil {
			return failed(err)
		}
		dir = next
	}
	defer unix.Close(dir)
	file, err := rolefile.OpenRegular(dir, PackKeepFile, filepath.Join(path, PackKeepFile), unix.O_WRONLY|unix.O_CREAT, 0o644)
	if err != nil {
		return failed(err)
	}
	return file.Close()
}

func guardPackClone(workspace Workspace) (string, error) {
	if workspace.Dir == "" || workspace.Clone == "" {
		return "", errors.New("refusing to pack the refs of no workspace and clone: no layout guard can hold an empty path")
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return "", err
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	info, err := os.Lstat(gitDir)
	switch {
	case err != nil:
		return "", fmt.Errorf("refusing to pack the refs of %s: %w", workspace.Clone, err)
	case info.Mode()&fs.ModeSymlink != 0:
		return "", fmt.Errorf("refusing to pack the refs of %s: %s is a symlink, which git never creates", workspace.Clone, gitDir)
	case !info.IsDir():
		return "", fmt.Errorf("refusing to pack the refs of %s: %s is no directory", workspace.Clone, gitDir)
	}
	if err := refusePackFiles(workspace.Clone, gitDir); err != nil {
		return "", err
	}
	if err := refusePackRefStorage(workspace.Clone, gitDir); err != nil {
		return "", err
	}
	if err := refusePackLinks(workspace.Clone, gitDir); err != nil {
		return "", err
	}
	return gitDir, nil
}

func refusePackFiles(clone, gitDir string) error {
	for _, name := range []string{"HEAD", "config", "packed-refs"} {
		path := filepath.Join(gitDir, name)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
		case !info.Mode().IsRegular():
			return fmt.Errorf("refusing to pack the refs of %s: %s is a %s, not a regular file", clone, path, rolefile.Kind(info.Mode()))
		}
	}
	if err := refusePackAlternates(clone, gitDir); err != nil {
		return err
	}
	commondir := filepath.Join(gitDir, "commondir")
	switch info, err := os.Lstat(commondir); {
	case err == nil:
		return fmt.Errorf("refusing to pack the refs of %s: %s is a %s, and git writes a commondir only in a worktree's git directory", clone, commondir, rolefile.Kind(info.Mode()))
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
	}
	return nil
}

func refusePackAlternates(clone, gitDir string) error {
	refused := func(err error) error {
		return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
	}
	dir, err := rolefile.OpenDirectory(unix.AT_FDCWD, gitDir, gitDir)
	if err != nil {
		return refused(err)
	}
	path := gitDir
	for _, name := range []string{"objects", "info"} {
		path = filepath.Join(path, name)
		next, err := rolefile.OpenDirectory(dir, name, path)
		_ = unix.Close(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return refused(err)
		}
		dir = next
	}
	defer unix.Close(dir)
	path = filepath.Join(path, "alternates")
	mode, err := rolefile.ModeAt(dir, "alternates")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return refused(&fs.PathError{Op: "fstatat", Path: path, Err: err})
	}
	if !mode.IsRegular() {
		return fmt.Errorf("refusing to pack the refs of %s: %s is a %s, not a regular file", clone, path, rolefile.Kind(mode))
	}
	return nil
}

const packConfigLimit = 1 << 20

const filesRefStorageLine = "\trefstorage = files"

func refusePackRefStorage(clone, gitDir string) error {
	path := filepath.Join(gitDir, "config")
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
	}
	defer file.Close()
	config, err := rolefile.ReadBounded(file, path, packConfigLimit)
	if err != nil {
		return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
	}
	n := 0
	for line := range strings.Lines(string(config)) {
		n++
		line = strings.TrimSuffix(line, "\n")
		if strings.Contains(strings.ToLower(line), "refstorage") && line != filesRefStorageLine {
			return fmt.Errorf("refusing to pack the refs of %s: line %d of %s names refstorage and is not %q, so git can take a ref storage other than files from it", clone, n, path, filesRefStorageLine)
		}
	}
	return nil
}

func refusePackLinks(clone, gitDir string) error {
	refs := filepath.Join(gitDir, "refs")
	jjRefs := filepath.Join(refs, "jj")
	linked := func(path string) error {
		return fmt.Errorf("refusing to pack the refs of %s: %s is a symlink, which git never creates", clone, path)
	}
	for _, dir := range []string{refs, jjRefs} {
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
		case info.Mode()&fs.ModeSymlink != 0:
			return linked(dir)
		}
	}
	return filepath.WalkDir(jjRefs, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return fmt.Errorf("refusing to pack the refs of %s: %w", clone, err)
		case entry.Type()&fs.ModeSymlink != 0:
			return linked(path)
		}
		return nil
	})
}

func PackLeftoversOf(workspace Workspace) ([]string, error) {
	if workspace.Dir == "" || workspace.Clone == "" {
		return nil, errors.New("refusing to look for what a pack of the refs left in no workspace and clone: no layout guard can hold an empty path")
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return nil, err
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	jjRefs := filepath.Join(gitDir, "refs", "jj")
	for _, dir := range []string{gitDir, filepath.Dir(jjRefs), jjRefs} {
		info, err := os.Lstat(dir)
		switch {
		case err == nil && info.Mode()&fs.ModeSymlink != 0:
			return nil, fmt.Errorf("refusing the files a pack of the refs of %s left: %s is a symlink, which git never creates", workspace.Clone, dir)
		case err == nil && dir == gitDir && !info.IsDir():
			return nil, fmt.Errorf("refusing the files a pack of the refs of %s left: %s is no directory", workspace.Clone, dir)
		case errors.Is(err, fs.ErrNotExist) && dir != gitDir:
		case err != nil:
			return nil, fmt.Errorf("refusing the files a pack of the refs of %s left: %w", workspace.Clone, err)
		}
	}
	var left []string
	for _, name := range []string{"packed-refs.lock", "packed-refs.new"} {
		path, err := leftAtTop(gitDir, name)
		if err != nil {
			return nil, err
		}
		if path != "" {
			left = append(left, path)
		}
	}
	err := walkLocks(jjRefs, "", func(path string, _ fs.DirEntry) error {
		left = append(left, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return left, nil
}

func RemoveStaleCacheLocks(gitDir string, now time.Time, log func(string)) error {
	why := "the repository cache's only writer is the fetch now starting"
	if err := removeLocksUnder(gitDir, now, log, why); err != nil {
		return err
	}
	pack := filepath.Join(gitDir, "objects", "pack")
	for _, dir := range []string{gitDir, filepath.Dir(pack), pack} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return nil
		}
	}
	entries, _ := os.ReadDir(pack)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "tmp_") {
			continue
		}
		path := filepath.Join(pack, name)
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("read the partial pack %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove the partial pack %s: %w", path, err)
		}
		log(fmt.Sprintf("removed the partial pack %s, last written %s ago: %s", path, now.Sub(info.ModTime()).Round(time.Second), why))
	}
	return nil
}

func walkLocks(dir, skip string, visit func(path string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist) && path == dir:
			return nil
		case err != nil:
			return fmt.Errorf("look for stale git locks in %s: %w", dir, err)
		case entry.IsDir() && skip != "" && path == skip:
			return fs.SkipDir
		case entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock"):
			return nil
		}
		return visit(path, entry)
	})
}

func removeLocksUnder(dir string, now time.Time, log func(string), why string) error {
	err := walkLocks(dir, "", func(path string, _ fs.DirEntry) error {
		return removeStaleLock(path, now, log, why)
	})
	if err != nil {
		return err
	}
	switch info, err := os.Lstat(dir); {
	case errors.Is(err, fs.ErrNotExist), err == nil && !info.IsDir():
		return nil
	case err != nil:
		return fmt.Errorf("look for a left packed-refs.new in %s: %w", dir, err)
	}
	left, err := leftAtTop(dir, "packed-refs.new")
	if err != nil || left == "" {
		return err
	}
	return removeStaleLock(left, now, log, why)
}

func leftAtTop(gitDir, name string) (string, error) {
	path := filepath.Join(gitDir, name)
	switch info, err := os.Lstat(path); {
	case err == nil && !info.IsDir():
		return path, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("look for a left %s in %s: %w", name, gitDir, err)
	}
	return "", nil
}

func removeStaleLock(path string, now time.Time, log func(string), why string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("read the stale git lock %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove the stale git lock %s: %w", path, err)
	}
	log(fmt.Sprintf("removed the stale git lock %s, last written %s ago: %s", path, now.Sub(info.ModTime()).Round(time.Second), why))
	return nil
}
