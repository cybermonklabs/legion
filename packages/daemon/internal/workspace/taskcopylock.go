package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const taskCopyLockSuffix = ".lock"

const taskCopyLockPoll = 100 * time.Millisecond

func lockTaskCopy(ctx context.Context, dir string, log func(string)) (func(), error) {
	file, err := openTaskCopyLock(dir)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the working copy %s, without which no provision of it runs: %w", dir, err)
	}
	took, err := tryFlock(file)
	if err == nil && !took {
		log(fmt.Sprintf("Another provision of the working copy %s holds its lock, through its checkout or while it brings the working copy up to date; this provision waits for the lock of its working copy, a flock of %s", dir, file.Name()))
		tick := time.NewTicker(taskCopyLockPoll)
		defer tick.Stop()
		for err == nil && !took {
			select {
			case <-ctx.Done():
				err = fmt.Errorf("wait for the lock of the working copy %s, a flock of %s: %w", dir, file.Name(), context.Cause(ctx))
			case <-tick.C:
				took, err = tryFlock(file)
			}
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { unlockTaskCopy(file) }, nil
}

func tryLockTaskCopy(dir string) (func(), error) {
	file, err := openTaskCopyLock(dir)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the working copy %s, without which no snapshot of it runs: %w", dir, err)
	}
	took, err := tryFlock(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !took {
		path := file.Name()
		_ = file.Close()
		return nil, fmt.Errorf("the working copy %s is locked (a flock of %s is held by another holder); refusing to snapshot it", dir, path)
	}
	return func() { unlockTaskCopy(file) }, nil
}

func openTaskCopyLock(dir string) (*os.File, error) {
	path := dir + taskCopyLockSuffix
	return rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY|unix.O_CREAT, 0o600)
}

func tryFlock(file *os.File) (bool, error) {
	err := flockFD(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return false, nil
	default:
		return false, fmt.Errorf("flock %s, the lock of a task's working copy: %w", file.Name(), err)
	}
}

func unlockTaskCopy(file *os.File) {
	_ = flockFD(int(file.Fd()), unix.LOCK_UN)
	_ = file.Close()
}
