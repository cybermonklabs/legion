//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package cipherclient

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func sessionDirectoryPrivate(info os.FileInfo) bool {
	return info.IsDir() && info.Mode().Perm()&0077 == 0 && sessionFileOwned(info)
}

func sessionFileOwned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func openSessionCacheRoot(lookup sessionCacheLookup, create bool) *os.Root {
	if !filepath.IsAbs(lookup.dir) {
		return nil
	}
	dir := filepath.Clean(lookup.dir)
	named, err := os.Lstat(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			lookup.failed("stat runtime directory", err)
		}
		return nil
	}
	if !sessionDirectoryPrivate(named) {
		return nil
	}
	runtime, err := os.OpenRoot(dir)
	if err != nil {
		lookup.failed("open runtime directory", err)
		return nil
	}
	defer func() { lookup.failed("close runtime directory", runtime.Close()) }()
	if !sameSessionCacheDirectory(runtime, named, lookup) {
		return nil
	}
	legion := openSessionCacheSubdir(runtime, "legion", create, lookup)
	if legion == nil {
		return nil
	}
	defer func() { lookup.failed("close cache parent directory", legion.Close()) }()
	return openSessionCacheSubdir(legion, "tokens", create, lookup)
}

func sameSessionCacheDirectory(dir *os.Root, named os.FileInfo, lookup sessionCacheLookup) bool {
	actual, err := dir.Stat(".")
	if err != nil {
		lookup.failed("stat opened cache directory", err)
		return false
	}
	if !sessionDirectoryPrivate(actual) || !os.SameFile(named, actual) {
		lookup.failed("verify opened cache directory", errSessionCacheFileChanged)
		return false
	}
	return true
}

func openSessionCacheSubdir(parent *os.Root, name string, create bool, lookup sessionCacheLookup) *os.Root {
	if create {
		if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			lookup.failed("create cache directory", err)
			return nil
		}
	}
	named, err := parent.Lstat(name)
	if err != nil {
		if create || !errors.Is(err, os.ErrNotExist) {
			lookup.failed("stat cache directory", err)
		}
		return nil
	}
	if !sessionDirectoryPrivate(named) {
		return nil
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		lookup.failed("open cache directory", err)
		return nil
	}
	if !sameSessionCacheDirectory(dir, named, lookup) {
		lookup.failed("close cache directory", dir.Close())
		return nil
	}
	return dir
}

func privateSessionCacheFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm() == 0600 && sessionFileOwned(info)
}

func openSessionCacheFile(root *os.Root, name string, flags int, lookup sessionCacheLookup) (*os.File, error) {
	named, err := root.Lstat(name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			lookup.failed("stat cache file", err)
		}
		return nil, err
	}
	if !privateSessionCacheFile(named) {
		return nil, errUnsafeSessionCacheFile
	}
	file, err := root.OpenFile(name, flags|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			lookup.failed("open cache file", err)
		}
		return nil, err
	}
	actual, err := file.Stat()
	lookup.failed("stat opened cache file", err)
	switch {
	case err != nil:
	case !privateSessionCacheFile(actual):
		err = errUnsafeSessionCacheFile
	case !os.SameFile(named, actual):
		err = errSessionCacheFileChanged
	}
	if err != nil {
		lookup.failed("close cache file", file.Close())
		return nil, err
	}
	return file, nil
}

func sessionCacheLockFile(root *os.Root, name string, create bool, lookup sessionCacheLookup) (*os.File, error) {
	file, err := openSessionCacheFile(root, name, os.O_RDWR, lookup)
	if !create || !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, errUnsafeSessionCacheFile) {
			lookup.failed("open cache lock", err)
		}
		return file, err
	}
	file, err = root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			lookup.failed("create cache lock", err)
		}
		return nil, err
	}
	if err := file.Chmod(0600); err != nil {
		lookup.failed("chmod cache lock", err)
		lookup.failed("close cache lock", file.Close())
		return nil, err
	}
	return file, nil
}

func lockSessionCache(ctx context.Context, lookup sessionCacheLookup, create bool) (*lockedSessionCache, error) {
	if err := ctx.Err(); create && err != nil {
		return nil, err
	}
	root := openSessionCacheRoot(lookup, create)
	if root == nil {
		return nil, ctx.Err()
	}
	name := lookup.key.name()
	file, err := takeSessionCacheLock(ctx, root, name+".lock", create, true, lookup)
	if file == nil {
		lookup.failed("close cache directory", root.Close())
		return nil, err
	}
	return &lockedSessionCache{root: root, lock: file, name: name, lookup: lookup}, nil
}

func takeSessionCacheLock(ctx context.Context, root *os.Root, name string, create, wait bool, lookup sessionCacheLookup) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			lookup.failed("lock cache", err)
			return nil, err
		}
		file, err := sessionCacheLockFile(root, name, create, lookup)
		if errors.Is(err, os.ErrExist) || errors.Is(err, errSessionCacheFileChanged) {
			continue
		}
		if err != nil {
			return nil, nil
		}
		if err := flockSessionCache(ctx, file, wait); err != nil {
			lookup.failed("close cache lock", file.Close())
			if err == unix.EWOULDBLOCK && !wait {
				return nil, nil
			}
			lookup.failed("lock cache", err)
			return nil, ctx.Err()
		}
		err = verifySessionCacheLock(root, name, file)
		if err == nil {
			return file, nil
		}
		lookup.failed("close cache lock", file.Close())
		if !errors.Is(err, errSessionCacheFileChanged) {
			lookup.failed("verify cache lock", err)
			return nil, nil
		}
	}
}

func verifySessionCacheLock(root *os.Root, name string, file *os.File) error {
	held, err := file.Stat()
	if err != nil {
		return err
	}
	named, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return errSessionCacheFileChanged
	}
	if err != nil {
		return err
	}
	if !os.SameFile(named, held) {
		return errSessionCacheFileChanged
	}
	if !privateSessionCacheFile(named) || !privateSessionCacheFile(held) {
		return errUnsafeSessionCacheFile
	}
	return nil
}

func flockSessionCache(ctx context.Context, file *os.File, wait bool) error {
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		switch err {
		case nil:
			return nil
		case unix.EINTR:
			continue
		case unix.EWOULDBLOCK:
			if !wait {
				return err
			}
			if ticker == nil {
				ticker = time.NewTicker(10 * time.Millisecond)
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
			}
		default:
			return err
		}
	}
}

const (
	sessionCacheSweepLock     = ".sweep.lock"
	sessionCacheSweepInterval = time.Minute
)

func (c *lockedSessionCache) reclaim(now time.Time) {
	sweep, _ := takeSessionCacheLock(context.Background(), c.root, sessionCacheSweepLock, true, false, c.lookup)
	if sweep == nil {
		return
	}
	defer func() { c.lookup.failed("close sweep lock", sweep.Close()) }()
	info, err := sweep.Stat()
	if err != nil {
		c.lookup.failed("stat sweep lock", err)
		return
	}
	age := time.Since(info.ModTime())
	if info.Size() != 0 && age >= 0 && age < sessionCacheSweepInterval {
		return
	}
	if _, err := sweep.WriteAt([]byte{1}, 0); err != nil {
		c.lookup.failed("write sweep marker", err)
		return
	}

	dir, err := c.root.Open(".")
	if err != nil {
		c.lookup.failed("open cache directory for cleanup", err)
		return
	}
	defer func() { c.lookup.failed("close cache cleanup directory", dir.Close()) }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		c.lookup.failed("read cache directory for cleanup", err)
		return
	}
	seen := make(map[string]bool)
	for _, file := range entries {
		if !file.Type().IsRegular() {
			continue
		}
		name := file.Name()
		stem, temporary := strings.CutSuffix(name, ".tmp")
		if temporary && strings.HasPrefix(name, ".token-") {
			info, err := file.Info()
			c.lookup.failed("stat interrupted cache write", err)
			if err == nil && privateSessionCacheFile(info) && now.Sub(info.ModTime()) > 30*time.Minute {
				c.remove(name)
			}
			continue
		}
		if !temporary {
			stem = strings.TrimSuffix(stem, ".lock")
		}
		if len(stem) != 64 || seen[stem] {
			continue
		}
		if _, err := hex.DecodeString(stem); err != nil {
			continue
		}
		seen[stem] = true
		if stem == c.name {
			c.remove(stem + ".tmp")
			continue
		}
		c.reclaimOther(stem, now)
	}
}

func (c *lockedSessionCache) reclaimOther(stem string, now time.Time) {
	lockName := stem + ".lock"
	lock, _ := takeSessionCacheLock(context.Background(), c.root, lockName, true, false, c.lookup)
	if lock == nil {
		return
	}
	defer func() { c.lookup.failed("close cache cleanup lock", lock.Close()) }()
	if !c.remove(stem + ".tmp") {
		return
	}
	entry, err := c.load(stem)
	if err != nil {
		return
	}
	if entry != nil && entry.sessionCacheKey.name() == stem {
		if token, _ := entry.credentials(now); token != nil {
			return
		}
	}
	if c.remove(stem) {
		c.remove(lockName)
	}
}
