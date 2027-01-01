//go:build linux

package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

type lockedDirectory struct {
	path string
	dir  *os.File
	lock *os.File
}

type preparedDirs struct {
	mu   sync.Mutex
	dirs []lockedDirectory
	done bool
}

func openPreparedDirs(paths ...string) (*preparedDirs, error) {
	p := &preparedDirs{}
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			_ = p.Close()
			return nil, err
		}
		dir, err := os.Open(abs)
		if err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("open executor directory %s: %w", abs, err)
		}
		info, err := dir.Stat()
		if err != nil || !info.IsDir() {
			_ = dir.Close()
			_ = p.Close()
			if err == nil {
				err = errors.New("not a directory")
			}
			return nil, fmt.Errorf("open executor directory %s: %w", abs, err)
		}
		item := lockedDirectory{path: abs, dir: dir}
		duplicate := false
		for _, existing := range p.dirs {
			held, statErr := existing.dir.Stat()
			if statErr != nil {
				_ = dir.Close()
				_ = p.Close()
				return nil, statErr
			}
			if os.SameFile(info, held) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			fd, openErr := unix.Openat(int(dir.Fd()), ".lock", unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
			if openErr != nil {
				_ = dir.Close()
				_ = p.Close()
				return nil, fmt.Errorf("open executor lock in %s: %w", abs, openErr)
			}
			item.lock = os.NewFile(uintptr(fd), filepath.Join(abs, ".lock"))
			if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
				_ = item.lock.Close()
				_ = dir.Close()
				_ = p.Close()
				return nil, fmt.Errorf("lock executor directory %s: %w", abs, err)
			}
		}
		p.dirs = append(p.dirs, item)
	}
	return p, nil
}

func (p *preparedDirs) Transfer() ([]lockedDirectory, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return nil, errors.New("executor directories already transferred or closed")
	}
	for _, item := range p.dirs {
		held, err := item.dir.Stat()
		if err != nil {
			return nil, err
		}
		current, err := os.Stat(item.path)
		if err != nil || !os.SameFile(held, current) {
			return nil, fmt.Errorf("executor directory %s changed during preparation", item.path)
		}
		if item.lock != nil {
			held, err = item.lock.Stat()
			if err != nil {
				return nil, err
			}
			current, err = os.Lstat(filepath.Join(item.path, ".lock"))
			if err != nil || !os.SameFile(held, current) {
				return nil, fmt.Errorf("executor lock in %s changed during preparation", item.path)
			}
		}
	}
	p.done = true
	return p.dirs, nil
}

func (p *preparedDirs) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return nil
	}
	p.done = true
	return closePreparedDirs(p.dirs)
}

func closePreparedDirs(dirs []lockedDirectory) error {
	var err error
	for _, item := range dirs {
		if item.lock != nil {
			err = errors.Join(err, unix.Flock(int(item.lock.Fd()), unix.LOCK_UN), item.lock.Close())
		}
		err = errors.Join(err, item.dir.Close())
	}
	return err
}
