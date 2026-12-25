package workspace

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const cloneLockPoll = 100 * time.Millisecond

func CloneLock(clone string) *CloneLocker {
	return &CloneLocker{gitDir: filepath.Join(clone, ".git"), fd: -1}
}

type CloneLocker struct {
	gitDir string
	mu     sync.Mutex
	fd     int
}

func (l *CloneLocker) Lock() {
	l.mu.Lock()
	l.fd, _ = l.flock(unix.LOCK_EX)
}

func (l *CloneLocker) LockContext(ctx context.Context) error {
	if l.TryLock() {
		return nil
	}
	tick := time.NewTicker(cloneLockPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the lock of the shared clone, a flock of %s: %w", l.gitDir, context.Cause(ctx))
		case <-tick.C:
			if l.TryLock() {
				return nil
			}
		}
	}
}

func (l *CloneLocker) TryLock() bool {
	if !l.mu.TryLock() {
		return false
	}
	fd, busy := l.flock(unix.LOCK_EX | unix.LOCK_NB)
	if busy {
		l.mu.Unlock()
		return false
	}
	l.fd = fd
	return true
}

func (l *CloneLocker) flock(how int) (fd int, busy bool) {
	fd, err := unix.Open(l.gitDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, false
	}
	if err = flockFD(fd, how); err == nil {
		return fd, false
	}
	_ = unix.Close(fd)
	return -1, errors.Is(err, unix.EWOULDBLOCK)
}

func flockFD(fd, how int) error {
	for {
		err := unix.Flock(fd, how)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func (l *CloneLocker) Unlock() {
	if l.fd >= 0 {
		_ = flockFD(l.fd, unix.LOCK_UN)
		_ = unix.Close(l.fd)
		l.fd = -1
	}
	l.mu.Unlock()
}
