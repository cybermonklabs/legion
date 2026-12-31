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

func (copy staleWorkspace) replayPatch(jj *os.File, pending pendingStaleUpdate, before, kept, body string) error {
	name := replayWorkspaceRecovery + pending.nonce + "-" + before + "-" + kept
	operation, err := copy.checkoutOperation()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(copy.ws.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	replay := filepath.Join(".jj", name)
	info, err := root.Lstat(replay)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := copy.stageReplay(root, jj, pending, name, operation, before, kept, body); err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("recovery of %s has an older replay record", kept)
	}
	manifest, err := root.Open(filepath.Join(replay, "replay.json"))
	if err != nil {
		return err
	}
	defer manifest.Close()
	var staged stagedReplay
	if err := json.NewDecoder(io.LimitReader(manifest, recoveryPatchLimit)).Decode(&staged); err != nil {
		return err
	}
	if staged.Operation != operation || len(staged.Files) == 0 {
		return fmt.Errorf("the checkout operation changed before replay of %s", kept)
	}
	for _, remove := range []bool{true, false} {
		for index, file := range staged.Files {
			if file.Remove != remove {
				continue
			}
			if err := copy.ctx.Err(); err != nil {
				return err
			}
			if err := copy.publishReplayFile(root, replay, index, file); err != nil {
				return err
			}
		}
	}
	return copy.ctx.Err()
}

func (copy staleWorkspace) stageReplay(root *os.Root, jj *os.File, pending pendingStaleUpdate, name, operation, before, kept, body string) error {
	files, err := copy.recoveryGit(copy.ws.Dir, "", recoveryPatchLimit, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", before, kept, "--")
	if err != nil {
		return err
	}
	paths, ok := strings.CutSuffix(string(files.stdoutBytes), "\x00")
	if !ok || paths == "" {
		return errors.New("the recovery patch has no paths")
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
	for path := range strings.SplitSeq(paths, "\x00") {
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
	if _, err := copy.recoveryGit(tree, body, 0, "apply", "--whitespace=nowarn", "-"); err != nil {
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
	return jj.Sync()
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

func (copy staleWorkspace) publishReplayFile(root *os.Root, replay string, index int, file stagedReplayFile) error {
	path := string(file.Path)
	if !validReplayPath(path) {
		return fmt.Errorf("invalid replay path %q", path)
	}
	from, to := filepath.Join(replay, "tree", path), path
	if file.Remove {
		from, to = path, filepath.Join(replay, "removed", strconv.Itoa(index))
		if _, err := root.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if _, err := root.Lstat(from); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			return nil
		}
		return err
	}
	current, err := replayPathIdentity(copy.ws.Dir, path)
	if err != nil {
		return err
	}
	if current != file.Preimage {
		return nil
	}
	if err := root.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := root.Rename(from, to); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(from), filepath.Dir(to)} {
		fd, err := root.Open(dir)
		if err != nil {
			return err
		}
		if err := errors.Join(fd.Sync(), fd.Close()); err != nil {
			return err
		}
	}
	return nil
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
