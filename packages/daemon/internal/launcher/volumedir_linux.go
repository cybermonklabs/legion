//go:build linux

package launcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const volumeOpenFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC

func openVolumeDir(path string) (*dirHandle, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return nil, &quotedPathError{op: "open", path: path, err: syscall.EINVAL}
	}
	fd, err := openRetrying(func() (int, error) {
		return unix.Open("/", volumeOpenFlags|syscall.O_DIRECTORY, 0)
	})
	if err != nil {
		return nil, &quotedPathError{op: "open", path: "/", err: err}
	}
	at := "/"
	for _, element := range strings.Split(strings.Trim(clean, "/"), "/") {
		if element == "" {
			break
		}
		at = filepath.Join(at, element)
		next, err := openElementAt(fd, element, at)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return handleOf(os.NewFile(uintptr(fd), clean), nil, clean)
}

func (d *dirHandle) open(name string) (*dirHandle, error) {
	fd, err := openElementAt(int(d.file.Fd()), name, name)
	if err != nil {
		return nil, err
	}
	return handleOf(os.NewFile(uintptr(fd), name), d, name)
}

func openElementAt(parent int, name, path string) (int, error) {
	if !isOneName(name) {
		return -1, &quotedPathError{op: "openat", path: path, err: syscall.EINVAL}
	}
	fd, err := openRetrying(func() (int, error) {
		return unix.Openat(parent, name, volumeOpenFlags, 0)
	})
	if err != nil {
		return -1, &quotedPathError{op: "openat", path: path, err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, &quotedPathError{op: "fstat", path: path, err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(fd)
		return -1, &quotedPathError{op: "openat", path: path, err: syscall.ENOTDIR}
	}
	return fd, nil
}

func removeEntryAt(dir *os.File, name string, names []byte) error {
	// A deleter's removal has no hook before its rmdir. The nil is written out because the claims
	// walk (internal/textcheck/claimwalk) resolves a function field only through what non-test
	// code stores in it.
	removal := treeRemoval{names: names, beforeRemoveDir: nil}
	return removal.removeAt(dir, name)
}

// The hooks let tests change a name between syscalls. A competing goroutine cannot reliably
// reach either window: after a failed unlink before open, or after an empty read before rmdir.
type treeRemoval struct {
	names                []byte
	betweenUnlinkAndOpen func(name string)
	beforeRemoveDir      func(name string) error
	orderNames           func([]string)
}

func (r *treeRemoval) removeAt(dir *os.File, name string) error {
	return r.remove(int(dir.Fd()), name)
}

func (r *treeRemoval) remove(parent int, name string) error {
	if !isOneName(name) {
		return &quotedPathError{op: "unlinkat", path: name, err: syscall.EINVAL}
	}
	if err := unlinkRetrying(parent, name, 0); err == nil || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	if r.betweenUnlinkAndOpen != nil {
		r.betweenUnlinkAndOpen(name)
	}
	fd, err := openElementAt(parent, name, name)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return nil
	case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENOTDIR):
		if err := unlinkRetrying(parent, name, 0); err != nil && !errors.Is(err, syscall.ENOENT) {
			return &quotedPathError{op: "unlinkat", path: name, err: err}
		}
		return nil
	case err != nil:
		return err
	}
	err = r.removeDir(parent, name, fd)
	_ = unix.Close(fd)
	return under(name, err)
}

const volumeRemovalPasses = 2

var errStillFilling = fmt.Errorf("names were still appearing in it after %d passes over its names", volumeRemovalPasses)

func (r *treeRemoval) removeDir(parent int, name string, fd int) error {
	var failed, refused error
	for pass := 1; ; {
		names, err := r.read(fd)
		if err != nil {
			return &quotedPathError{op: "getdents", err: err}
		}
		if len(names) == 0 {
			if refused != nil {
				return &quotedPathError{op: "unlinkat", err: refused}
			}
			if r.beforeRemoveDir != nil {
				err = r.beforeRemoveDir(name)
			}
			if err == nil {
				err = unlinkRetrying(parent, name, unix.AT_REMOVEDIR)
			}
			switch {
			case err == nil, errors.Is(err, syscall.ENOENT):
				return nil
			case !errors.Is(err, syscall.ENOTEMPTY):
				return &quotedPathError{op: "unlinkat", err: err}
			}
			refused, failed = err, nil
			continue
		}
		refused = nil
		if pass > volumeRemovalPasses {
			if failed != nil {
				return failed
			}
			return &quotedPathError{op: "getdents", err: errStillFilling}
		}
		var first error
		removed := false
		for _, child := range names {
			if err := r.remove(fd, child); err != nil {
				first = stillStanding(first, err)
				continue
			}
			removed = true
		}
		if !removed {
			return first
		}
		failed = stillStanding(failed, first)
		pass++
	}
}

func stillStanding(held, next error) error {
	if held == nil || next != nil && errors.Is(held, errStillFilling) && !errors.Is(next, errStillFilling) {
		return next
	}
	return held
}

func (r *treeRemoval) read(fd int) ([]string, error) {
	if _, err := unix.Seek(fd, 0, io.SeekStart); err != nil {
		return nil, err
	}
	var names []string
	for {
		n, err := unix.Getdents(fd, r.names)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if n <= 0 {
			if r.orderNames != nil {
				r.orderNames(names)
			}
			return names, nil
		}
		_, _, names = unix.ParseDirent(r.names[:n], -1, names)
	}
}

func unlinkRetrying(parent int, name string, flags int) error {
	for {
		if err := unix.Unlinkat(parent, name, flags); err != syscall.EINTR {
			return err
		}
	}
}

func rootOverDescriptor(file *os.File) (*os.Root, error) {
	return os.OpenRoot(descriptorPath(int(file.Fd())))
}
