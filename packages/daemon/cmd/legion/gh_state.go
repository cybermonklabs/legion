//go:build !legion_worker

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

var (
	ghOpenDir = func(dir string) (*os.File, error) {
		return os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	}
	ghOpenAt = openNoFollow
)

func ghOpenPrivate(dir, name string, uid int) (*os.File, os.FileInfo, error) {
	parent, err := ghOpenDir(dir)
	if err != nil {
		return nil, nil, err
	}
	defer parent.Close()
	if _, err := ghOpenedAs(parent, dir, fs.ModeDir, uid); err != nil {
		return nil, nil, err
	}
	fd, err := ghOpenAt(int(parent.Fd()), name)
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, name)
	file := os.NewFile(uintptr(fd), path)
	info, err := ghOpenedAs(file, path, 0, uid)
	if err != nil {
		file.Close()
		return nil, info, err
	}
	return file, info, nil
}

var errGhReplaced = errors.New("the path names another file than the one opened")

func ghOpenedAs(file *os.File, path string, kind fs.FileMode, uid int) (os.FileInfo, error) {
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if opened.Mode().Type() != kind || !ghPrivate(opened, uid) {
		return opened, fs.ErrPermission
	}
	found, err := os.Lstat(path)
	if err != nil {
		return opened, err
	}
	if found.Mode().Type() != kind {
		return opened, fs.ErrPermission
	}
	if !os.SameFile(opened, found) {
		if ghPrivate(found, uid) {
			return opened, errGhReplaced
		}
		return opened, fs.ErrPermission
	}
	return opened, nil
}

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
	lock, _, err := ghOpenPrivate(dir, ".lock", uid)
	if err != nil {
		return fs.ErrPermission
	}
	defer lock.Close()
	if err := ghFlockContext(ctx, lock); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	if _, err := ghOpenedAs(lock, path, 0, uid); err != nil {
		return fs.ErrPermission
	}
	return work()
}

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

func ghPrivate(info os.FileInfo, uid int) bool {
	return ghOwnedBy(info, uid) && info.Mode().Perm()&0o077 == 0
}

func ghOwnedBy(info os.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}
