package workspace

import (
	"crypto/sha256"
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
	Atomic    bool
	Files     []stagedReplayFile
}

type stagedReplayFile struct {
	Path          []byte
	Preimage      string
	Remove        bool
	MovedPreimage string
	Digest        string
}

type incompleteReplayError struct{ error }

func (err incompleteReplayError) Unwrap() error { return err.error }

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
	staged, err := readStagedReplay(root, replay)
	if err != nil {
		return false, err
	}
	if len(staged.Files) == 0 {
		return false, fmt.Errorf("the replay of %s has no staged files", kept)
	}
	if err := jj.Sync(); err != nil {
		return false, incompleteReplayError{err}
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
	obstructed := false
	for _, remove := range []bool{true, false} {
		for index, file := range staged.Files {
			if file.Remove != remove || len(allowed) != 0 && !allowed[string(file.Path)] {
				continue
			}
			if err := copy.ctx.Err(); err != nil {
				return false, err
			}
			if err := copy.publishReplayFile(root, replay, index, file, children, operation == staged.Operation, staged.Atomic); err != nil {
				var ancestor *fs.PathError
				if errors.Is(err, unix.ELOOP) && errors.As(err, &ancestor) {
					if relative, relErr := filepath.Rel(copy.ws.Dir, ancestor.Path); relErr == nil && validReplayPath(relative) {
						obstructed = true
						continue
					}
				}
				return false, incompleteReplayError{err}
			}
		}
	}
	return !obstructed && copy.replayApplied(body), copy.ctx.Err()
}

func readStagedReplay(root *os.Root, replay string) (stagedReplay, error) {
	var staged stagedReplay
	path := filepath.Join(root.Name(), replay, "replay.json")
	parent, name, err := rolefile.OpenParent(path)
	if err != nil {
		return staged, err
	}
	defer rolefile.CloseWalked(parent)
	manifest, err := rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
	if err != nil {
		return staged, err
	}
	defer manifest.Close()
	err = json.NewDecoder(io.LimitReader(manifest, recoveryPatchLimit)).Decode(&staged)
	return staged, err
}

func replayDisplacements(root *os.Root, replay string) ([]fs.DirEntry, error) {
	info, err := root.Lstat(replay)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dir, err := openReplayDirectory(filepath.Join(root.Name(), replay, "removed"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	return entries, errors.Join(err, dir.Close())
}

type replayArchiveState uint8

const (
	archiveEmpty replayArchiveState = iota
	archiveUnchanged
	archiveDifferent
	archiveUnverified
)

func inspectReplayArchive(root *os.Root, replay string) (replayArchiveState, error) {
	entries, err := replayDisplacements(root, replay)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return archiveUnverified, nil
	}
	if err != nil {
		return archiveUnverified, err
	}
	if len(entries) == 0 {
		return archiveEmpty, nil
	}
	staged, err := readStagedReplay(root, replay)
	if err != nil || !staged.Atomic {
		return archiveUnverified, nil
	}
	for _, entry := range entries {
		index, err := strconv.Atoi(entry.Name())
		if err != nil || index < 0 || index >= len(staged.Files) || strconv.Itoa(index) != entry.Name() {
			return archiveUnverified, nil
		}
		file := staged.Files[index]
		archived := filepath.Join(replay, "removed", entry.Name())
		if entry.IsDir() && !file.Remove && replayIsDir(file.Preimage) {
			child, err := openReplayDirectory(filepath.Join(root.Name(), archived))
			if err != nil {
				return archiveUnverified, err
			}
			names, err := child.Readdirnames(1)
			if err != nil && !errors.Is(err, io.EOF) {
				return archiveUnverified, errors.Join(err, child.Close())
			}
			if err := child.Close(); err != nil {
				return archiveUnverified, err
			}
			if len(names) == 0 {
				continue
			}
			return archiveDifferent, nil
		}
		if entry.IsDir() || file.MovedPreimage == "" || entry.Type().IsRegular() && file.Digest == "" {
			return archiveUnverified, nil
		}
		matches, err := replayMovedPreimageMatches(root, archived, file)
		if err != nil {
			return archiveUnverified, err
		}
		if !matches {
			return archiveDifferent, nil
		}
	}
	return archiveUnchanged, nil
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
	staged := stagedReplay{Operation: operation, Atomic: true}
	blocked := make(map[string]bool)
	for _, path := range names {
		if !validReplayPath(path) {
			return fmt.Errorf("invalid recovery patch path %q", path)
		}
		file := stagedReplayFile{Path: []byte(path)}
		stat, err := replayPathStat(copy.ws.Dir, path)
		if errors.Is(err, unix.ELOOP) {
			blocked[path] = true
		} else if err != nil {
			return err
		} else if stat != nil {
			file.Preimage = replayIdentity(stat)
			file.MovedPreimage = replayMovedIdentity(stat)
			file.Digest, err = stageReplayPreimage(root, path, filepath.Join(tree, path))
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, fs.ErrNotExist) {
				blocked[path] = true
			} else if err != nil {
				return err
			}
		}
		staged.Files = append(staged.Files, file)
	}
	var checkErr error
	if len(blocked) == 0 {
		_, checkErr = copy.recoveryGit(tree, body, 0, "apply", "--check", "--whitespace=nowarn", "-")
		var gitExit workspaceCommandExit
		if checkErr != nil && !errors.As(checkErr, &gitExit) {
			return checkErr
		}
	}
	if checkErr != nil || len(blocked) != 0 {
		staged.Files, err = copy.applyIndependentReplay(tree, before, kept, staged.Files, blocked)
		if err != nil {
			return err
		}
		if len(staged.Files) == 0 {
			return errors.Join(checkErr, errors.New("the recovery patch has no applicable paths"))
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
	if err := syncReplayTree(temp); err != nil {
		return err
	}
	if err := rolefile.RenameNoReplace(int(jj.Fd()), tempName, name); err != nil {
		return err
	}
	return nil
}

func syncReplayTree(tree string) error {
	return filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() && !entry.Type().IsRegular() {
			return err
		}
		var file *os.File
		if entry.IsDir() {
			file, err = openReplayDirectory(path)
		} else {
			parent, name, openErr := rolefile.OpenParent(path)
			if openErr != nil {
				return openErr
			}
			file, err = rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
			rolefile.CloseWalked(parent)
		}
		if err != nil {
			return err
		}
		return errors.Join(file.Sync(), file.Close())
	})
}

func (copy staleWorkspace) applyIndependentReplay(tree, before, kept string, files []stagedReplayFile, blocked map[string]bool) ([]stagedReplayFile, error) {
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
			path := string(file.Path)
			if blocked[path] {
				paths = nil
				break
			}
			paths = append(paths, path)
		}
		if len(paths) == 0 {
			continue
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

func stageReplayPreimage(root *os.Root, path, staged string) (string, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		return "", err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		dest, err := root.Readlink(path)
		if err != nil {
			return "", err
		}
		return "", os.Symlink(dest, staged)
	case info.IsDir():
		return "", os.MkdirAll(staged, info.Mode().Perm())
	case info.Mode().IsRegular():
		file, err := root.OpenFile(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return "", err
		}
		defer file.Close()
		output, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", err
		}
		digest := sha256.New()
		_, err = io.Copy(io.MultiWriter(output, digest), file)
		return fmt.Sprintf("%x", digest.Sum(nil)), errors.Join(err, output.Chmod(info.Mode().Perm()), output.Close())
	default:
		return "", fmt.Errorf("recovery cannot stage %s with mode %s", path, info.Mode())
	}
}

func (copy staleWorkspace) publishReplayFile(root *os.Root, replay string, index int, file stagedReplayFile, children map[string][]string, sameOperation, atomic bool) error {
	path := string(file.Path)
	from := filepath.Join(replay, "tree", path)
	removed := filepath.Join(replay, "removed", strconv.Itoa(index))
	if !file.Remove {
		staged, err := root.Lstat(from)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			return syncReplayDirs(root, path, from, removed)
		}
		if err != nil {
			return err
		}
		if !atomic {
			if existing, err := root.Lstat(path); err == nil && os.SameFile(staged, existing) {
				if err := syncReplayDirs(root, path); err != nil {
					return err
				}
				if err := root.Remove(from); err != nil {
					return incompleteReplayError{err}
				}
				return syncReplayDirs(root, from)
			}
		}
	} else if !atomic {
		if _, err := root.Lstat(removed); err == nil {
			return syncReplayDirs(root, removed)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if !atomic {
		return incompleteReplayError{fmt.Errorf("the older recovery journal %s cannot establish publication of %q", replay, path)}
	}
	switch {
	case !file.Remove && replayIsDir(file.Preimage):
		current, err := replayPathIdentity(copy.ws.Dir, path)
		if err != nil {
			return err
		}
		if current == "" {
			if !sameOperation {
				return nil
			}
			if _, err := root.Lstat(removed); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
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
		}
	case file.Remove || file.Preimage != "":
		cleared, err := copy.displaceReplayPreimage(root, path, removed, file, sameOperation)
		if err != nil || !cleared || file.Remove {
			return err
		}
	}
	if parent := filepath.Dir(path); parent != "." {
		if err := mkdirReplayParents(filepath.Join(copy.ws.Dir, parent)); err != nil {
			return err
		}
	}
	if err := copy.renameReplayNoReplace(from, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return incompleteReplayError{err}
	}
	return syncReplayDirs(root, path, from, removed)
}

func (copy staleWorkspace) displaceReplayPreimage(root *os.Root, path, removed string, file stagedReplayFile, sameOperation bool) (bool, error) {
	_, err := root.Lstat(removed)
	movedNow := errors.Is(err, fs.ErrNotExist)
	if !movedNow && err != nil {
		return false, incompleteReplayError{err}
	}
	if movedNow {
		current, err := replayPathIdentity(copy.ws.Dir, path)
		if err != nil {
			return false, err
		}
		if current != file.Preimage {
			return false, syncReplayDirs(root, removed, path)
		}
		if err := copy.renameReplayNoReplace(path, removed); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return false, syncReplayDirs(root, removed, path)
			}
			return false, incompleteReplayError{err}
		}
	}
	if err := syncReplayDirs(root, removed, path); err != nil {
		return false, err
	}
	matches, err := replayMovedPreimageMatches(root, removed, file)
	if err != nil {
		return false, incompleteReplayError{err}
	}
	if matches {
		return movedNow || sameOperation, nil
	}
	if err := copy.renameReplayNoReplace(removed, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, incompleteReplayError{fmt.Errorf("preserve a later write to %q in %s: %w", path, filepath.Join(copy.ws.Dir, removed), err)}
	}
	return false, syncReplayDirs(root, removed, path)
}

func replayMovedPreimageMatches(root *os.Root, removed string, file stagedReplayFile) (bool, error) {
	stat, err := replayPathStat(root.Name(), removed)
	if err != nil || stat == nil || replayMovedIdentity(stat) != file.MovedPreimage {
		return false, err
	}
	if file.Digest == "" {
		return true, nil
	}
	fd, err := root.OpenFile(removed, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, fd)
	return fmt.Sprintf("%x", digest.Sum(nil)) == file.Digest, errors.Join(err, fd.Close())
}

func (copy staleWorkspace) renameReplayNoReplace(from, to string) error {
	sourceDir, sourceName, err := rolefile.OpenParent(filepath.Join(copy.ws.Dir, from))
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(sourceDir)
	destDir, destName, err := rolefile.OpenParent(filepath.Join(copy.ws.Dir, to))
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(destDir)
	if err := rolefile.RenameNoReplaceAt(sourceDir, sourceName, destDir, destName); err != nil {
		return &os.LinkError{Op: "rename without replacing", Old: from, New: to, Err: err}
	}
	return nil
}

func (copy staleWorkspace) pruneReplayDirectory(path string, children map[string][]string) (bool, error) {
	for _, child := range children[path] {
		removed, err := copy.pruneReplayDirectory(child, children)
		if err != nil || !removed {
			return false, err
		}
	}
	parent, entry, err := rolefile.OpenParent(filepath.Join(copy.ws.Dir, path))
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

func openReplayDirectory(path string) (*os.File, error) {
	parent, name, err := rolefile.OpenParent(path)
	if err != nil {
		return nil, err
	}
	defer rolefile.CloseWalked(parent)
	fd, err := rolefile.OpenAncestor(parent, name, path, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func mkdirReplayParents(path string) error {
	parent, name, err := rolefile.OpenParent(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := mkdirReplayParents(filepath.Dir(path)); err != nil {
			return err
		}
		parent, name, err = rolefile.OpenParent(path)
	}
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	if err := rolefile.Mkdirat(parent, name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

func syncReplayDirs(root *os.Root, paths ...string) error {
	seen := make(map[string]bool)
	var obstruction error
	for _, path := range paths {
		for dir := filepath.Dir(path); !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			fd, err := openReplayDirectory(filepath.Join(root.Name(), dir))
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
				continue
			}
			if errors.Is(err, unix.ELOOP) && validReplayPath(dir) {
				obstruction = err
				continue
			}
			if err == nil {
				err = errors.Join(fd.Sync(), fd.Close())
			}
			if err != nil {
				return incompleteReplayError{fmt.Errorf("sync the recovery directory %s: %w", dir, err)}
			}
		}
	}
	return obstruction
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
	stat, err := replayPathStat(root, path)
	if stat == nil {
		return "", err
	}
	return replayIdentity(stat), nil
}

func replayPathStat(root, path string) (*unix.Stat_t, error) {
	parent, entry, err := rolefile.OpenParent(filepath.Join(root, path))
	var stat unix.Stat_t
	if err == nil {
		err = unix.Fstatat(parent, entry, &stat, unix.AT_SYMLINK_NOFOLLOW)
		rolefile.CloseWalked(parent)
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &stat, nil
}

func replayIdentity(stat *unix.Stat_t) string {
	return fmt.Sprintf("%d %d %d %d %d", stat.Dev, stat.Ino, stat.Mode, stat.Ctim.Sec, stat.Ctim.Nsec)
}

func replayMovedIdentity(stat *unix.Stat_t) string {
	return fmt.Sprintf("%d %d %d %d %d %d", stat.Dev, stat.Ino, stat.Mode, stat.Size, stat.Mtim.Sec, stat.Mtim.Nsec)
}
