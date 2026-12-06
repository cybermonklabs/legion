package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The stores `legion gh` keeps under a legion-gh directory, its call log (appendGhCallLog), the
// file its guard's visibility reads hand their counts through (openGuardFile) and its session REST
// budget (newGhBudget) in the role's state home, $XDG_STATE_HOME where the pane holds an absolute
// one and $HOME/.local/state where it does not (xdgstate.StateHome), its copies of gh's help
// (ghHelpKeep) in the role's own state volume (or the state home where there is none), and its
// sealed REST answers (ghRelayCache) in the user's cache directory, make their directories, open
// their files and write them through these helpers, so all of them hold one rule: a directory that
// is no link, and a file that is no link, each owned by this process's user with no permission for
// its group or for others (ghPrivate), and a file written whole or not at all (ghReplaceFile). The
// REST cache also seals answers against readers with the same user.

// ghStateDir makes dir with mode 0700 where it is missing and says whether it is one this user may
// write a store into: a directory, not a link to one, owned by uid, which it then sets to mode 0700.
func ghStateDir(dir string, uid int) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !ghOwnedBy(info, uid) {
		return false
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return false
		}
	}
	return true
}

// ghOpenDir and ghOpenAt are ghOpenPrivate's opens of its directory and of the file in it. A test
// replaces them with opens that follow a link.
var (
	ghOpenDir = func(dir string) (*os.File, error) {
		return os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	}
	ghOpenAt = openNoFollow
)

// ghOpenPrivate opens the file name in the directory dir for reading, where neither is a link and
// both are uid's alone (ghPrivate), and says whether it did. The directory is opened with
// O_NOFOLLOW and the file through openNoFollow, and each is checked by its open descriptor, so
// nothing can be swapped in between the check and the read.
//
// Neither open is trusted to refuse a link. Under gVisor, the kernel every Legion pod runs, an
// open of a link to a directory with O_DIRECTORY|O_NOFOLLOW opens the directory the link names,
// where Linux answers ELOOP (measured on 2026-11-18 under gVisor 4.19.0). So after each open,
// ghOpenedAs reads the path with Lstat, and the open is refused unless the path holds the same
// file as the descriptor and that file is no link.
func ghOpenPrivate(dir, name string, uid int) (*os.File, bool) {
	parent, err := ghOpenDir(dir)
	if err != nil {
		return nil, false
	}
	defer parent.Close()
	if !ghOpenedAs(parent, dir, fs.ModeDir, uid) {
		return nil, false
	}
	fd, err := ghOpenAt(int(parent.Fd()), name)
	if err != nil {
		return nil, false
	}
	path := filepath.Join(dir, name)
	file := os.NewFile(uintptr(fd), path)
	if !ghOpenedAs(file, path, 0, uid) {
		file.Close()
		return nil, false
	}
	return file, true
}

// ghOpenedAs says whether file, just opened from path, is uid's alone (ghPrivate) and of the type
// kind (fs.ModeDir for a directory, 0 for a regular file), and whether Lstat of path finds the same
// file: of that type too, so not a link, with the descriptor's device and inode (os.SameFile).
func ghOpenedAs(file *os.File, path string, kind fs.FileMode, uid int) bool {
	opened, err := file.Stat()
	if err != nil || opened.Mode().Type() != kind || !ghPrivate(opened, uid) {
		return false
	}
	found, err := os.Lstat(path)
	return err == nil && found.Mode().Type() == kind && os.SameFile(opened, found)
}

// ghWithDirLock serializes a store on a stable, private lock inode. Check both descriptors
// against their paths, including on kernels that follow links despite O_NOFOLLOW.
// Work that must not start after cancellation checks ctx.Err inside work. Refunds may proceed.
func ghWithDirLock(ctx context.Context, dir string, uid int, work func() error) error {
	if dir == "" || !ghStateDir(dir, uid) {
		return fs.ErrPermission
	}
	path := filepath.Join(dir, ".lock")
	created, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDONLY, 0o600)
	if err == nil {
		if err := created.Close(); err != nil {
			return err
		}
	} else if !os.IsExist(err) {
		return err
	}
	lock, ok := ghOpenPrivate(dir, ".lock", uid)
	if !ok {
		return fs.ErrPermission
	}
	defer lock.Close()
	if err := ghFlockContext(ctx, lock); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	if !ghOpenedAs(lock, path, 0, uid) {
		return fs.ErrPermission
	}
	return work()
}

// ghFlockContext follows workspace.CloneLocker.LockContext's nonblocking flock and ticker
// pattern. Try once even after cancellation: an uncontended refund can still return its charge.
// Callers that must not start canceled work check ctx.Err after taking the lock.
func ghFlockContext(ctx context.Context, file *os.File) error {
	var tick *time.Ticker
	defer func() {
		if tick != nil {
			tick.Stop()
		}
	}()
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if tick == nil {
			tick = time.NewTicker(100 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// ghReplaceFile writes data as the file at path: into a file of mode 0600 made beside it, whose
// name starts with prefix, renamed over it, so a reader finds the old file or the new one whole.
// A file that cannot be written leaves the old one.
func ghReplaceFile(path, prefix string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), prefix)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ghPrivate says whether info is uid's and no one else's: owned by that user, with no permission
// for its group or for others.
func ghPrivate(info os.FileInfo, uid int) bool {
	return ghOwnedBy(info, uid) && info.Mode().Perm()&0o077 == 0
}

// ghOwnedBy says whether uid owns info.
func ghOwnedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}
