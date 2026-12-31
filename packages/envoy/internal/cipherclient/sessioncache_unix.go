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
	lookup.failed("stat opened cache directory", err)
	return err == nil && sessionDirectoryPrivate(actual) && os.SameFile(named, actual)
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

func openSessionCacheFile(root *os.Root, name string, flags int, lookup sessionCacheLookup) *os.File {
	named, err := root.Lstat(name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			lookup.failed("stat cache file", err)
		}
		return nil
	}
	if !privateSessionCacheFile(named) {
		return nil
	}
	file, err := root.OpenFile(name, flags|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		lookup.failed("open cache file", err)
		return nil
	}
	actual, err := file.Stat()
	lookup.failed("stat opened cache file", err)
	if err != nil || !privateSessionCacheFile(actual) || !os.SameFile(named, actual) {
		lookup.failed("close cache file", file.Close())
		return nil
	}
	return file
}

func sessionCacheLockFile(root *os.Root, name string, create bool, lookup sessionCacheLookup) *os.File {
	if file := openSessionCacheFile(root, name, os.O_RDWR, lookup); file != nil || !create {
		return file
	}
	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return openSessionCacheFile(root, name, os.O_RDWR, lookup)
	}
	if err != nil {
		lookup.failed("create cache lock", err)
		return nil
	}
	if err := file.Chmod(0600); err != nil {
		lookup.failed("chmod cache lock", err)
		lookup.failed("close cache lock", file.Close())
		return nil
	}
	return file
}

func lockSessionCache(ctx context.Context, lookup sessionCacheLookup, create bool) (*lockedSessionCache, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := openSessionCacheRoot(lookup, create)
	if root == nil {
		return nil, nil
	}
	name := lookup.key.name()
	file := sessionCacheLockFile(root, name+".lock", create, lookup)
	if file == nil {
		lookup.failed("close cache directory", root.Close())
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
			lookup.failed("lock cache", err)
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
			lookup.failed("lock cache", err)
			cache.close()
			return nil, nil
		}
	}
}

func (c *lockedSessionCache) reclaim(now time.Time) {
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
		if len(stem) != 64 {
			continue
		}
		if _, err := hex.DecodeString(stem); err != nil {
			continue
		}
		if stem == c.name {
			if temporary {
				c.remove(name)
			}
			continue
		}
		c.reclaimOther(stem, name, temporary, now)
	}
}

func (c *lockedSessionCache) reclaimOther(stem, name string, temporary bool, now time.Time) {
	lock := sessionCacheLockFile(c.root, stem+".lock", false, c.lookup)
	if lock == nil {
		return
	}
	defer func() { c.lookup.failed("close cache cleanup lock", lock.Close()) }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if err != unix.EWOULDBLOCK && err != unix.EINTR {
			c.lookup.failed("lock cache entry for cleanup", err)
		}
		return
	}
	if temporary {
		c.remove(name)
		return
	}
	if entry := c.load(name); entry != nil && (entry.Version != sessionCacheVersion || !now.Before(entry.Token.Expiry) || !now.Before(entry.Token.RenewsAt)) {
		c.remove(name)
	}
}
