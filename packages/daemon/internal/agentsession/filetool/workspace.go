package filetool

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Lock the parent directory, not the file inode: a replacement changes the
// inode. All held children on this executor, including other sessions, use
// this lock. Descriptors pin the directories used for subsequent operations.
type directory struct {
	f   *os.File
	id  inode
	ref string
}

type inode struct{ dev, ino uint64 }

type target struct {
	name string // canonical absolute name used for read records
	base string
	dir  *directory
}

func (t target) path() string { return filepath.Join(t.dir.ref, t.base) }

// lockTargets canonicalizes all paths and takes each distinct directory lock
// once, in (device, inode) order so multi-file patches do not deadlock.
func lockTargets(paths map[string]bool) (map[string]target, func(), error) {
	dirs := make(map[inode]*directory)
	byName := make(map[string]*directory)
	targets := make(map[string]target, len(paths))
	closeAll := func() {
		for _, dir := range dirs {
			_ = dir.f.Close()
		}
	}
	ok := false
	defer func() {
		if !ok {
			closeAll()
		}
	}()
	// New paths may need directories. Make those before opening any target.
	for path, create := range paths {
		if create {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, nil, err
			}
		}
	}
	for path := range paths {
		parent, err := filepath.Abs(filepath.Dir(path))
		if err == nil {
			parent, err = filepath.EvalSymlinks(parent)
		}
		if err != nil {
			return nil, nil, err
		}
		dir := byName[parent]
		if dir == nil {
			f, err := os.OpenFile(parent, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
			if err != nil {
				return nil, nil, err
			}
			var st unix.Stat_t
			if err := unix.Fstat(int(f.Fd()), &st); err != nil {
				_ = f.Close()
				return nil, nil, err
			}
			id := inode{uint64(st.Dev), uint64(st.Ino)}
			dir = dirs[id]
			if dir == nil {
				dir = &directory{f: f, id: id, ref: fmt.Sprintf("/proc/self/fd/%d", f.Fd())}
				dirs[id] = dir
			} else {
				_ = f.Close()
			}
			byName[parent] = dir
		}
		base := filepath.Base(path)
		targets[path] = target{name: filepath.Join(parent, base), base: base, dir: dir}
		if base == "." || base == ".." || base == string(filepath.Separator) {
			return nil, nil, fmt.Errorf("%q is not a regular file", path)
		}
	}
	order := make([]*directory, 0, len(dirs))
	for _, dir := range dirs {
		order = append(order, dir)
	}
	slices.SortFunc(order, func(a, b *directory) int {
		return cmp.Or(cmp.Compare(a.id.dev, b.id.dev), cmp.Compare(a.id.ino, b.id.ino))
	})
	for _, dir := range order {
		for {
			err := unix.Flock(int(dir.f.Fd()), unix.LOCK_EX)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("lock workspace directory: %w", err)
			}
			break
		}
	}
	ok = true
	return targets, closeAll, nil
}

type fileState struct {
	info os.FileInfo
	stat unix.Stat_t
	sum  [sha256.Size]byte
}

func openRegular(t target, flags int, singleLink bool) (*os.File, fileState, error) {
	// O_PATH pins the inode without opening it for I/O (e.g. on a FIFO).
	// Check its type before opening that same inode for read or write.
	var state fileState
	handle, err := os.OpenFile(t.path(), unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, state, err
	}
	defer handle.Close()
	state.info, err = handle.Stat()
	if err != nil {
		return nil, fileState{}, err
	}
	if !state.info.Mode().IsRegular() {
		return nil, fileState{}, fmt.Errorf("%q is not a regular file (symbolic links and special files are refused)", t.name)
	}
	if err := unix.Fstat(int(handle.Fd()), &state.stat); err != nil {
		return nil, fileState{}, err
	}
	if singleLink && state.stat.Nlink != 1 {
		return nil, fileState{}, fmt.Errorf("%q has multiple hard links; atomic replacement would break them", t.name)
	}
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", handle.Fd()), flags, 0)
	if err != nil {
		return nil, fileState{}, fmt.Errorf("open %q: %w", t.name, err)
	}
	return f, state, nil
}

// snapshot hashes the entire current file, streaming when its content isn't needed.
func snapshot(t target, wantText bool) (fileState, string, error) {
	f, state, err := openRegular(t, os.O_RDONLY, true)
	if errors.Is(err, os.ErrNotExist) {
		return fileState{}, "", nil
	}
	if err != nil {
		return fileState{}, "", err
	}
	defer f.Close()
	hash := sha256.New()
	var text strings.Builder
	var dest io.Writer = hash
	if wantText {
		dest = io.MultiWriter(&text, hash)
	}
	if _, err := io.Copy(dest, f); err != nil {
		return fileState{}, "", err
	}
	hash.Sum(state.sum[:0])
	return state, text.String(), nil
}

func (old fileState) matches(now fileState) bool {
	if old.info == nil || now.info == nil {
		return old.info == nil && now.info == nil
	}
	return os.SameFile(old.info, now.info) && old.info.Mode() == now.info.Mode() &&
		old.stat.Uid == now.stat.Uid && old.stat.Gid == now.stat.Gid &&
		old.stat.Ctim == now.stat.Ctim && old.sum == now.sum
}

type fileChange struct {
	target
	before fileState
	mode   fileState // the source's mode and ownership, including when moving it
	text   string
	remove bool
	temp   string
}

func (c *fileChange) stage() error {
	if c.remove {
		return nil
	}
	if c.before.info != nil {
		// Directory write permission must not let the tool replace a read-only
		// file that it could not have opened for writing in place.
		f, state, err := openRegular(c.target, os.O_WRONLY, true)
		if err != nil {
			return err
		}
		_ = f.Close()
		if !os.SameFile(c.before.info, state.info) {
			return fmt.Errorf("%q changed while preparing the write; read it again", c.name)
		}
	}
	mode := os.FileMode(0o644) // OpenFile applies the tool user's umask to new files.
	if c.mode.info != nil {
		mode = 0o600 // Keep staged bytes private until ownership and mode are set.
	}
	c.temp = filepath.Join(c.dir.ref, ".legion-file-"+rand.Text())
	f, err := os.OpenFile(c.temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		c.temp = ""
		return fmt.Errorf("stage %q in its directory: %w", c.name, err)
	}
	defer f.Close()
	if _, err := f.WriteString(c.text); err != nil {
		return err
	}
	if c.mode.info != nil {
		var st unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &st); err != nil {
			return err
		}
		if st.Uid != c.mode.stat.Uid || st.Gid != c.mode.stat.Gid {
			if err := f.Chown(int(c.mode.stat.Uid), int(c.mode.stat.Gid)); err != nil {
				return fmt.Errorf("preserve ownership: %w", err)
			}
		}
		if err := f.Chmod(c.mode.info.Mode()); err != nil {
			return fmt.Errorf("preserve mode: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func (c *fileChange) cleanup() {
	if c.temp != "" {
		_ = os.Remove(c.temp)
	}
}

func (c *fileChange) publish() (bool, error) {
	// A non-cooperating writer (e.g. Bash or an editor) does not hold our
	// lock. Check again immediately before replacing the directory entry.
	now, _, err := snapshot(c.target, false)
	if err != nil {
		return false, err
	}
	if !c.before.matches(now) {
		return false, fmt.Errorf("%q changed while preparing the write; read it again", c.name)
	}
	var dir unix.Stat_t
	err = unix.Stat(filepath.Dir(c.name), &dir)
	if err != nil || c.dir.id != (inode{uint64(dir.Dev), uint64(dir.Ino)}) {
		return false, fmt.Errorf("the directory of %q changed while preparing the write; read the file again", c.name)
	}
	switch {
	case c.remove:
		err = os.Remove(c.path())
	case c.before.info == nil:
		err = unix.Renameat2(unix.AT_FDCWD, c.temp, int(c.dir.f.Fd()), c.base, unix.RENAME_NOREPLACE)
	default:
		err = os.Rename(c.temp, c.path())
	}
	if err != nil {
		return false, err
	}
	c.temp = ""
	return true, c.dir.f.Sync()
}

// Stage all writes first, then publish them. A later failure cannot undo an
// earlier rename safely, so report exactly which paths were already changed.
func publishChanges(changes []fileChange) error {
	for i := range changes {
		c := &changes[i]
		defer c.cleanup()
		if err := c.stage(); err != nil {
			return fmt.Errorf("%q: %w (no files changed)", c.name, err)
		}
	}
	var changed []string
	for i := range changes {
		c := &changes[i]
		done, err := c.publish()
		if done {
			changed = append(changed, fmt.Sprintf("%q", c.name))
		}
		if err != nil {
			if len(changed) == 0 {
				return fmt.Errorf("%q: %w (no files changed)", c.name, err)
			}
			return fmt.Errorf("%q: %w (files already changed: %s)", c.name, err, strings.Join(changed, ", "))
		}
	}
	return nil
}
