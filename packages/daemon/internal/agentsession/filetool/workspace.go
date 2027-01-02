package filetool

import (
	"cmp"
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

type directory struct {
	f  *os.File
	id inode
}

type inode struct{ dev, ino uint64 }

func (d *directory) fd() int { return int(d.f.Fd()) }

func (d *directory) lstat(name string, st *unix.Stat_t) error {
	return unix.Fstatat(d.fd(), name, st, unix.AT_SYMLINK_NOFOLLOW)
}

func (d *directory) unlink(name string) error { return unix.Unlinkat(d.fd(), name, 0) }

func (d *directory) rename(from, to string) error { return unix.Renameat(d.fd(), from, d.fd(), to) }

func (d *directory) createExclusive(name string, mode os.FileMode) (*os.File, error) {
	fd, err := unix.Openat(d.fd(), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

type target struct {
	name     string
	authored string
	linked   bool
	base     string
	dir      *directory
}

type madeDirectory struct {
	name string
	info os.FileInfo
}

func makeParents(path string, made *[]madeDirectory) error {
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("%q is not a directory", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return fmt.Errorf("cannot find a parent directory for %q", path)
	}
	if err := makeParents(parent, made); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				return nil
			}
		}
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	*made = append(*made, madeDirectory{path, info})
	return nil
}

func lockTargets(paths map[string]bool) (map[string]target, func(), error) {
	dirs := make(map[inode]*directory)
	byName := make(map[string]*directory)
	targets := make(map[string]target, len(paths))
	var made []madeDirectory
	closeAll := func() {
		for i := len(made) - 1; i >= 0; i-- {
			d := made[i]
			if now, err := os.Lstat(d.name); err == nil && os.SameFile(d.info, now) {
				_ = unix.Rmdir(d.name)
			}
		}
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
	for path, create := range paths {
		if create {
			if err := makeParents(filepath.Dir(path), &made); err != nil {
				return nil, nil, err
			}
		}
	}
	for path := range paths {
		authored, err := filepath.Abs(path)
		if err != nil {
			return nil, nil, err
		}
		named := authored
		linked := false
		if info, err := os.Lstat(authored); err == nil && info.Mode()&os.ModeSymlink != 0 {
			linked = true
			if named, err = filepath.EvalSymlinks(authored); err != nil {
				return nil, nil, fmt.Errorf("resolve symbolic link %q: %w", authored, err)
			}
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(named))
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
				dir = &directory{f: f, id: id}
				dirs[id] = dir
			} else {
				_ = f.Close()
			}
			byName[parent] = dir
		}
		base := filepath.Base(named)
		targets[path] = target{name: filepath.Join(parent, base), base: base, authored: authored, linked: linked, dir: dir}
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

func (rev revisions) lockChanges(paths map[string]bool) (map[string]target, func(), error) {
	targets, unlock, err := lockTargets(paths)
	if err != nil {
		return nil, nil, err
	}
	swept := make(map[inode]bool)
	for _, t := range targets {
		if swept[t.dir.id] {
			continue
		}
		if err := sweepStages(rev.stages, t.dir); err != nil {
			unlock()
			return nil, nil, fmt.Errorf("%q: %w (no files changed)", t.name, err)
		}
		swept[t.dir.id] = true
	}
	return targets, unlock, nil
}

type fileState struct {
	info os.FileInfo
	stat unix.Stat_t
	sum  [sha256.Size]byte
}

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
