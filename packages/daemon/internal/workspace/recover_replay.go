package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const recoveryPatchLimit = 32 << 20

type stagedReplay struct {
	Operation string
	Files     []stagedReplayFile
}

type stagedReplayFile struct {
	Path     []byte
	Preimage string
	Remove   bool
}

type replaySyncError struct{ error }

func (err replaySyncError) Unwrap() error { return err.error }

func (copy staleWorkspace) replayApplied(body string) bool {
	_, err := copy.recoveryGit(copy.ws.Dir, body, 0, "apply", "--reverse", "--check", "--whitespace=nowarn", "-")
	return err == nil
}

func (copy staleWorkspace) replayPatch(jj *os.File, pending pendingStaleUpdate, before, kept, body string, paths []string) (bool, error) {
	name := replayWorkspaceRecovery + pending.nonce + "-" + before + "-" + kept
	operation, err := copy.checkoutOperation()
	if err != nil {
		return false, err
	}
	root, err := os.OpenRoot(copy.ws.Dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	replay := filepath.Join(".jj", name)
	info, err := root.Lstat(replay)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if copy.replayApplied(body) {
			return true, nil
		}
		if err := copy.stageReplay(root, jj, pending, name, operation, before, kept, body, paths); err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, fmt.Errorf("recovery of %s has an older replay record", kept)
	}
	manifest, err := root.Open(filepath.Join(replay, "replay.json"))
	if err != nil {
		return false, err
	}
	defer manifest.Close()
	var staged stagedReplay
	if err := json.NewDecoder(io.LimitReader(manifest, recoveryPatchLimit)).Decode(&staged); err != nil {
		return false, err
	}
	if len(staged.Files) == 0 {
		return false, fmt.Errorf("the replay of %s has no staged files", kept)
	}
	if err := jj.Sync(); err != nil {
		return false, replaySyncError{err}
	}
	allowed := make(map[string]bool, len(paths))
	for _, path := range paths {
		allowed[path] = true
	}
	children := make(map[string][]string)
	known := make(map[string]bool)
	for _, file := range staged.Files {
		path := string(file.Path)
		if !validReplayPath(path) {
			return false, fmt.Errorf("invalid replay path %q", path)
		}
		if !file.Remove || len(allowed) != 0 && !allowed[path] {
			continue
		}
		for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
			if known[dir] {
				break
			}
			known[dir] = true
			parent := filepath.Dir(dir)
			children[parent] = append(children[parent], dir)
		}
	}
	for _, remove := range []bool{true, false} {
		for index, file := range staged.Files {
			if file.Remove != remove || len(allowed) != 0 && !allowed[string(file.Path)] {
				continue
			}
			if err := copy.ctx.Err(); err != nil {
				return false, err
			}
			if err := copy.publishReplayFile(root, replay, index, file, children, operation == staged.Operation); err != nil {
				return false, err
			}
		}
	}
	return copy.replayApplied(body), copy.ctx.Err()
}

func (copy staleWorkspace) replayPaths(before, kept string, paths []string) ([]string, error) {
	args := append([]string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", before, kept, "--"}, paths...)
	files, err := copy.recoveryGit(copy.ws.Dir, "", recoveryPatchLimit, args...)
	if err != nil || len(files.stdoutBytes) == 0 {
		return nil, err
	}
	names, ok := strings.CutSuffix(string(files.stdoutBytes), "\x00")
	if !ok {
		return nil, errors.New("the recovery patch has incomplete paths")
	}
	return strings.Split(names, "\x00"), nil
}

func (copy staleWorkspace) replayDiff(before, kept string, paths []string) (string, error) {
	args := append([]string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", before, kept, "--"}, paths...)
	result, err := copy.recoveryGit(copy.ws.Dir, "", recoveryPatchLimit, args...)
	return string(result.stdoutBytes), err
}

func (copy staleWorkspace) stageReplay(root *os.Root, jj *os.File, pending pendingStaleUpdate, name, operation, before, kept, body string, paths []string) error {
	names, err := copy.replayPaths(before, kept, paths)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp(jj.Name(), replayWorkspaceRecovery+pending.nonce+"-preparing-")
	if err != nil {
		return err
	}
	tempName := filepath.Base(temp)
	defer func() { _ = rolefile.RemoveTreeAt(int(jj.Fd()), jj.Name(), tempName) }()
	tree := filepath.Join(temp, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(temp, "removed"), 0o700); err != nil {
		return err
	}
	staged := stagedReplay{Operation: operation}
	for _, path := range names {
		if !validReplayPath(path) {
			return fmt.Errorf("invalid recovery patch path %q", path)
		}
		preimage, err := replayPathIdentity(copy.ws.Dir, path)
		if err != nil {
			return err
		}
		if preimage != "" {
			if err := stageReplayPreimage(root, path, filepath.Join(tree, path)); err != nil {
				return err
			}
		}
		staged.Files = append(staged.Files, stagedReplayFile{Path: []byte(path), Preimage: preimage})
	}
	var gitExit workspaceCommandExit
	if _, checkErr := copy.recoveryGit(tree, body, 0, "apply", "--check", "--whitespace=nowarn", "-"); checkErr != nil {
		if !errors.As(checkErr, &gitExit) {
			return checkErr
		}
		staged.Files, err = copy.applyIndependentReplay(tree, before, kept, staged.Files)
		if err != nil {
			return err
		}
		if len(staged.Files) == 0 {
			return checkErr
		}
	} else if _, err := copy.recoveryGit(tree, body, 0, "apply", "--whitespace=nowarn", "-"); err != nil {
		return err
	}
	for index := range staged.Files {
		info, err := os.Lstat(filepath.Join(tree, string(staged.Files[index].Path)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR) {
			return err
		}
		staged.Files[index].Remove = err != nil || info.IsDir()
	}
	manifest, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	if len(manifest) > recoveryPatchLimit {
		return errors.New("the replay manifest exceeds its size limit")
	}
	if err := os.WriteFile(filepath.Join(temp, "replay.json"), manifest, 0o600); err != nil {
		return err
	}
	if err := filepath.WalkDir(temp, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Type()&os.ModeSymlink != 0 {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		return errors.Join(file.Sync(), file.Close())
	}); err != nil {
		return err
	}
	if err := rolefile.RenameNoReplace(int(jj.Fd()), tempName, name); err != nil {
		return err
	}
	return nil
}

func (copy staleWorkspace) applyIndependentReplay(tree, before, kept string, files []stagedReplayFile) ([]stagedReplayFile, error) {
	changed := make(map[string]bool, len(files))
	for _, file := range files {
		changed[string(file.Path)] = true
	}
	groups := make(map[string]int, len(files))
	var related [][]stagedReplayFile
	for _, file := range files {
		path := string(file.Path)
		anchor := path
		for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
			if changed[dir] {
				anchor = dir
			}
		}
		group, exists := groups[anchor]
		if !exists {
			group = len(related)
			groups[anchor] = group
			related = append(related, nil)
		}
		related[group] = append(related[group], file)
	}
	var applied []stagedReplayFile
	var gitExit workspaceCommandExit
	for _, files := range related {
		if err := copy.ctx.Err(); err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(files))
		for _, file := range files {
			paths = append(paths, string(file.Path))
		}
		body, err := copy.replayDiff(before, kept, paths)
		if err != nil {
			return nil, err
		}
		if body == "" {
			continue
		}
		if _, err := copy.recoveryGit(tree, body, 0, "apply", "--check", "--whitespace=nowarn", "-"); err != nil {
			if errors.As(err, &gitExit) {
				continue
			}
			return nil, err
		}
		if _, err := copy.recoveryGit(tree, body, 0, "apply", "--whitespace=nowarn", "-"); err != nil {
			return nil, err
		}
		applied = append(applied, files...)
	}
	return applied, copy.ctx.Err()
}

func stageReplayPreimage(root *os.Root, path, staged string) error {
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		dest, err := root.Readlink(path)
		if err != nil {
			return err
		}
		return os.Symlink(dest, staged)
	case info.IsDir():
		return os.MkdirAll(staged, info.Mode().Perm())
	case info.Mode().IsRegular():
		file, err := root.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		output, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(output, file)
		return errors.Join(err, output.Chmod(info.Mode().Perm()), output.Close())
	default:
		return fmt.Errorf("recovery cannot stage %s with mode %s", path, info.Mode())
	}
}

func (copy staleWorkspace) publishReplayFile(root *os.Root, replay string, index int, file stagedReplayFile, children map[string][]string, sameOperation bool) error {
	path := string(file.Path)
	from, to := filepath.Join(replay, "tree", path), path
	removed := filepath.Join(replay, "removed", strconv.Itoa(index))
	if file.Remove {
		from, to = path, removed
		if _, err := root.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				return err
			}
			return syncReplayDirs(root, to, from)
		}
	} else {
		staged, err := root.Lstat(from)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			return syncReplayDirs(root, to, from)
		}
		if err != nil {
			return err
		}
		if existing, err := root.Lstat(to); err == nil && os.SameFile(staged, existing) {
			if err := syncReplayDirs(root, to); err != nil {
				return err
			}
			if err := root.Remove(from); err != nil {
				return err
			}
			return syncReplayDirs(root, from)
		}
	}
	current, err := replayPathIdentity(copy.ws.Dir, path)
	if err != nil {
		return err
	}
	if !file.Remove && replayIsDir(file.Preimage) {
		if current == "" {
			if _, err := root.Lstat(removed); err != nil || !sameOperation {
				return nil
			}
		} else {
			if replayEntry(current) != replayEntry(file.Preimage) {
				return nil
			}
			if err := root.Mkdir(removed, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if err := syncReplayDirs(root, removed); err != nil {
				return err
			}
			cleared, err := copy.pruneReplayDirectory(path, children)
			if err != nil || !cleared {
				return err
			}
			current = ""
		}
	} else if current != file.Preimage {
		return nil
	}
	if err := root.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if !file.Remove && current == "" {
		if err := root.Link(from, to); errors.Is(err, fs.ErrExist) {
			return nil
		} else if err != nil {
			return err
		}
		if err := syncReplayDirs(root, to); err != nil {
			return err
		}
		if err := root.Remove(from); err != nil {
			return err
		}
	} else if err := root.Rename(from, to); err != nil {
		return err
	}
	return syncReplayDirs(root, to, from)
}

func (copy staleWorkspace) pruneReplayDirectory(path string, children map[string][]string) (bool, error) {
	for _, child := range children[path] {
		removed, err := copy.pruneReplayDirectory(child, children)
		if err != nil || !removed {
			return false, err
		}
	}
	parent, entry, err := rolefile.OpenParent(filepath.Join(copy.ws.Dir, path), 0)
	if err == nil {
		err = rolefile.Unlinkat(parent, entry, unix.AT_REMOVEDIR)
		rolefile.CloseWalked(parent)
	}
	switch {
	case err == nil || errors.Is(err, fs.ErrNotExist):
		return true, nil
	case errors.Is(err, unix.ENOTEMPTY), errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.EEXIST):
		return false, nil
	default:
		return false, err
	}
}

func syncReplayDirs(root *os.Root, paths ...string) error {
	seen := make(map[string]bool)
	for _, path := range paths {
		for dir := filepath.Dir(path); !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			fd, err := root.OpenFile(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
				continue
			}
			if err == nil {
				err = errors.Join(fd.Sync(), fd.Close())
			}
			if err != nil {
				return replaySyncError{fmt.Errorf("sync the recovery directory %s: %w", dir, err)}
			}
		}
	}
	return nil
}

func replayEntry(identity string) string {
	fields := strings.Fields(identity)
	if len(fields) != 5 {
		return ""
	}
	return strings.Join(fields[:3], " ")
}

func replayIsDir(identity string) bool {
	fields := strings.Fields(identity)
	if len(fields) != 5 {
		return false
	}
	mode, err := strconv.ParseUint(fields[2], 10, 32)
	return err == nil && mode&unix.S_IFMT == unix.S_IFDIR
}

func validReplayPath(path string) bool {
	top, _, _ := strings.Cut(path, string(filepath.Separator))
	return filepath.IsLocal(path) && filepath.Clean(path) == path && path != "." && top != ".git" && top != ".jj"
}

func replayPathIdentity(root, path string) (string, error) {
	full := filepath.Join(root, path)
	parent, entry, err := rolefile.OpenParent(full, 0)
	var stat unix.Stat_t
	if err == nil {
		err = unix.Fstatat(parent, entry, &stat, unix.AT_SYMLINK_NOFOLLOW)
		rolefile.CloseWalked(parent)
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %d %d %d %d", stat.Dev, stat.Ino, stat.Mode, stat.Ctim.Sec, stat.Ctim.Nsec), nil
}
