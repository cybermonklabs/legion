//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package cipherclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func sessionDirectoryPrivate(info os.FileInfo, err error) bool {
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0 && sessionFileOwned(info)
}

func sessionFileOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func openSessionCacheRoot(dir string, create bool) *os.Root {
	if !filepath.IsAbs(dir) {
		return nil
	}
	dir = filepath.Clean(dir)
	named, err := os.Lstat(dir)
	if !sessionDirectoryPrivate(named, err) {
		return nil
	}
	runtime, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer runtime.Close()
	actual, err := runtime.Stat(".")
	if !sessionDirectoryPrivate(actual, err) || !os.SameFile(named, actual) {
		return nil
	}
	legion := openSessionCacheSubdir(runtime, "legion", create)
	if legion == nil {
		return nil
	}
	defer legion.Close()
	return openSessionCacheSubdir(legion, "tokens", create)
}

func openSessionCacheSubdir(parent *os.Root, name string, create bool) *os.Root {
	if create {
		if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil
		}
	}
	named, err := parent.Lstat(name)
	if !sessionDirectoryPrivate(named, err) {
		return nil
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil
	}
	actual, err := dir.Stat(".")
	if !sessionDirectoryPrivate(actual, err) || !os.SameFile(named, actual) {
		_ = dir.Close()
		return nil
	}
	return dir
}

func privateSessionCacheFile(info os.FileInfo, err error) bool {
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && sessionFileOwned(info)
}

func openSessionCacheFile(root *os.Root, name string, flags int) *os.File {
	named, err := root.Lstat(name)
	if !privateSessionCacheFile(named, err) {
		return nil
	}
	file, err := root.OpenFile(name, flags|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	actual, err := file.Stat()
	if !privateSessionCacheFile(actual, err) || !os.SameFile(named, actual) {
		_ = file.Close()
		return nil
	}
	return file
}

func sessionCacheLockFile(root *os.Root, name string, create bool) *os.File {
	if create {
		file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			if err := file.Chmod(0600); err == nil {
				return file
			}
			_ = file.Close()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil
		}
	}
	return openSessionCacheFile(root, name, os.O_RDWR)
}

func lockSessionCache(ctx context.Context, lookup sessionCacheLookup, create bool) (*lockedSessionCache, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := openSessionCacheRoot(lookup.dir, create)
	if root == nil {
		return nil, nil
	}
	name := lookup.key.name()
	file := sessionCacheLockFile(root, name+".lock", create)
	if file == nil {
		_ = root.Close()
		return nil, nil
	}
	cache := &lockedSessionCache{root: root, lock: file, name: name, lookup: lookup}
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			cache.close()
			return nil, err
		}
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch err {
		case nil:
			return cache, nil
		case unix.EINTR:
			continue
		case unix.EWOULDBLOCK:
			if ticker == nil {
				ticker = time.NewTicker(10 * time.Millisecond)
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
			}
		default:
			cache.close()
			return nil, nil
		}
	}
}
