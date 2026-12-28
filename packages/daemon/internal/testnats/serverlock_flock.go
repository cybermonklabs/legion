package testnats

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

var errNoPlainLockFile = errors.New("not a regular file with one link")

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
