package testnats

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// errNoPlainLockFile is the refusal of a lock path that is not a regular file with one link.
var errNoPlainLockFile = errors.New("not a regular file with one link")

// tryFlock takes an exclusive flock on the lock file at path, making the file when none is there,
// and reports held when another open of it has one. Another user can plant a link at a shared
// path, so it opens without following one and refuses any file but a regular one with one link,
// and it changes the mode only of a file it made itself. It opens read-only, which flock on a
// local file system needs no more than, and without blocking, so a FIFO at path is refused rather
// than waited on.
func tryFlock(path string) (release func(), held bool, err error) {
	f, err := openLockFile(path)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}, false, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return nil, true, nil
	}
	return nil, false, err
}

// openLockFile opens the lock file at path, making it first when none is there.
func openLockFile(path string) (*os.File, error) {
	for {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err == nil {
			if err := plainFile(f, path); err != nil {
				_ = f.Close()
				return nil, err
			}
			return f, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err := makeLockFile(path); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
}

// plainFile refuses f, opened at path, unless it is a regular file with one link: a hard link
// another user made to a file of this user's has two.
func plainFile(f *os.File, path string) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return fmt.Errorf("the lock file %s (mode %v): %w", path, info.Mode(), errNoPlainLockFile)
	}
	return nil
}

// makeLockFile puts a file of mode 0644 at path, so another user can open it to lock it whatever
// this user's umask. It makes the file under a name of its own and moves it to path only once its
// mode is set, so no open finds it with the mode the umask gave it. The move answers EEXIST where
// something is at path (rolefile.RenameNoReplace), except in the window a stat-then-rename leaves,
// where it replaces a file another maker moved there in between, and both makers then lock files
// of their own. On darwin, where the lock is taken in /tmp, APFS has the flag that closes the
// window, and on Linux only tests take this lock, each in a directory of its own. On any other
// system, such as freebsd, RenameNoReplace is the stat-then-rename and the window stays open in
// /tmp; nothing of this repository builds or tests on such a system.
func makeLockFile(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	err = f.Chmod(0o644)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		if err = rolefile.RenameNoReplace(unix.AT_FDCWD, f.Name(), path); err != nil {
			err = &os.LinkError{Op: "rename", Old: f.Name(), New: path, Err: err}
		}
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
