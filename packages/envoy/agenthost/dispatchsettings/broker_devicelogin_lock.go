package dispatchsettings

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	deviceLoginMostBytes = 64 * 1024
	loginLockRetry       = 100 * time.Millisecond
	loginStealStaleMs    = 5_000
	loginLockRead        = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_NOFOLLOW
)

func deviceLoginStaleLockMs() float64 { return float64(tradeAttemptMs()) / 2 }

func loginLockHeartbeat() time.Duration {
	return time.Duration(deviceLoginStaleLockMs() / 3 * float64(time.Millisecond))
}

type loginLockOptions struct {
	sleep func(ctx context.Context, wait time.Duration)
	at    func(step string)
}

func (o loginLockOptions) reached(step string) {
	if o.at != nil {
		o.at(step)
	}
}

func sleepWithin(ctx context.Context, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

type lockSeen struct {
	dev, ino uint64
	mtimeNs  int64
	value    string
}

func (s *lockSeen) mtimeMs() float64 { return float64(s.mtimeNs) / 1e6 }

func lockSeenOf(stat *unix.Stat_t) *lockSeen {
	return &lockSeen{dev: uint64(stat.Dev), ino: uint64(stat.Ino), mtimeNs: stat.Mtim.Nano()}
}

func nowMs() float64 { return float64(time.Now().UnixMilli()) }

func lockStatOrNone(path, what string) (*lockSeen, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, errors.New("read " + what + ": " + readErrorCode(err))
	}
	return lockSeenOf(&stat), nil
}

func createOwnLock(path, value, named string) (bool, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) {
			return false, nil
		}
		return false, errors.New("take the lock beside " + named + ": " + readErrorCode(err))
	}
	_, wrote := file.WriteString(value)
	closed := file.Close()
	if wrote != nil {
		return false, &codedError{message: wrote.Error(), code: readErrorCode(wrote), syscall: "write"}
	}
	if closed != nil {
		return false, &codedError{message: closed.Error(), code: readErrorCode(closed), syscall: "close"}
	}
	return true, nil
}

func lookLock(path, what string) (*lockSeen, error) {
	fd, err := unix.Open(path, loginLockRead|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return lockStatOrNone(path, what)
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, errors.New("read " + what + ": " + readErrorCode(err))
	}
	seen := lockSeenOf(&stat)
	if stat.Mode&unix.S_IFMT == unix.S_IFREG && stat.Size <= deviceLoginMostBytes {
		if raw, err := io.ReadAll(file); err == nil {
			seen.value = decodeUTF8(raw)
		}
	}
	if err := file.Close(); err != nil {
		return nil, errors.New("read " + what + ": " + readErrorCode(err))
	}
	return seen, nil
}

func sameLockFile(was *lockSeen) func(*lockSeen) bool {
	return func(seen *lockSeen) bool {
		return seen.dev == was.dev && seen.ino == was.ino && seen.mtimeNs == was.mtimeNs && seen.value == was.value
	}
}

func removeLockIfStill(path string, isIt func(*lockSeen) bool, what string) (bool, error) {
	moved := path + ".stale-" + hookkit.RandomUUID()
	if err := os.Rename(path, moved); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return true, nil
		}
		return false, errors.New("move " + what + " aside: " + readErrorCode(err))
	}
	took, err := lookLock(moved, what)
	if err != nil {
		return false, err
	}
	same := took != nil && isIt(took)
	if !same {
		_ = os.Link(moved, path)
	}
	if err := unix.Unlink(moved); err != nil && !errors.Is(err, unix.ENOENT) {
		return false, errors.New("remove " + what + ", moved aside: " + readErrorCode(err))
	}
	return same, nil
}

func removeOwnLock(path, value, what string) error {
	seen, err := lookLock(path, what)
	if err != nil || seen == nil || seen.value != value {
		return err
	}
	_, err = removeLockIfStill(path, func(took *lockSeen) bool { return took.value == value }, what)
	return err
}

func takeStaleLock(lock, mine, named string, options loginLockOptions) (taken bool, err error) {
	locked := "the lock beside " + named
	found, err := lockStatOrNone(lock, locked)
	if err != nil || found == nil {
		return found == nil && err == nil, err
	}
	if nowMs()-found.mtimeMs() <= deviceLoginStaleLockMs() {
		return false, nil
	}
	options.reached("lock-stale")
	steal := lock + ".steal"
	stealing := "the take-over lock beside " + named
	own, err := createOwnLock(steal, mine, named)
	if err != nil {
		return false, err
	}
	if !own {
		taking, err := lookLock(steal, stealing)
		if err != nil {
			return false, err
		}
		if taking != nil && nowMs()-taking.mtimeMs() > loginStealStaleMs {
			options.reached("steal-stale")
			if _, err := removeLockIfStill(steal, sameLockFile(taking), "the dead take-over lock beside "+named); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	defer func() {
		if released := removeOwnLock(steal, mine, stealing); released != nil {
			taken, err = false, released
		}
	}()
	again, err := lookLock(lock, locked)
	if err != nil || again == nil {
		return again == nil && err == nil, err
	}
	if nowMs()-again.mtimeMs() <= deviceLoginStaleLockMs() {
		return false, nil
	}
	options.reached("taking")
	return removeLockIfStill(lock, sameLockFile(again), "the stale lock beside "+named)
}

var (
	takingMu sync.Mutex
	taking   = map[string]int{}
)

func markTaking(path string, by int) {
	takingMu.Lock()
	defer takingMu.Unlock()
	if left := taking[path] + by; left > 0 {
		taking[path] = left
	} else {
		delete(taking, path)
	}
}

func beatLock(lock string) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(max(loginLockHeartbeat(), time.Millisecond))
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				now := time.Now()
				_ = os.Chtimes(lock, now, now)
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

func withLoginLock(ctx context.Context, path, named string, work func(held func() (bool, error)) error, options loginLockOptions) error {
	lock := path + ".lock"
	locked := "the lock beside " + named
	mine := strconv.Itoa(os.Getpid()) + " " + hookkit.RandomUUID() + "\n"
	wait := options.sleep
	if wait == nil {
		wait = sleepWithin
	}
	markTaking(path, 1)
	defer markTaking(path, -1)
	for {
		if ctx.Err() != nil {
			return newLockHeldError(locked, context.Cause(ctx))
		}
		took, err := createOwnLock(lock, mine, named)
		if err != nil {
			return err
		}
		if took {
			break
		}
		stale, err := takeStaleLock(lock, mine, named, options)
		if err != nil {
			return err
		}
		if !stale {
			wait(ctx, loginLockRetry)
		}
	}
	stop := beatLock(lock)
	held := func() (bool, error) {
		seen, err := lookLock(lock, locked)
		return err == nil && seen != nil && seen.value == mine, err
	}
	if err := work(held); err != nil {
		stop()
		_ = removeOwnLock(lock, mine, locked)
		return err
	}
	stop()
	return removeOwnLock(lock, mine, locked)
}

// DeviceLoginLockHeldBy is whether the process pid holds the lock beside the device login at path:
// this process from the moment it starts to take the lock, and any process whose pid the lock file
// names.
func DeviceLoginLockHeldBy(path string, pid int) bool {
	if pid == os.Getpid() {
		takingMu.Lock()
		_, held := taking[path]
		takingMu.Unlock()
		if held {
			return true
		}
	}
	fd, err := unix.Open(path+".lock", loginLockRead|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	file := os.NewFile(uintptr(fd), path+".lock")
	defer file.Close()
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	buffer := make([]byte, deviceLoginMostBytes)
	n, _ := file.ReadAt(buffer, 0)
	return strings.HasPrefix(decodeUTF8(buffer[:n]), strconv.Itoa(pid)+" ")
}

var (
	temporaryLoginCopy = regexp.MustCompile(`^\.device-login-[0-9a-f-]{36}\.json\.tmp$`)
	uuidForm           = regexp.MustCompile(`^[0-9a-f-]{36}$`)
)

func namedWithUUID(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	return ok && uuidForm.MatchString(rest)
}

func removeUntouched(dir string, left func(name string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !left(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err == nil && nowMs()-float64(info.ModTime().UnixNano())/1e6 > deviceLoginStaleLockMs() {
			_ = unix.Unlink(path)
		}
	}
}

func removeLeftLocks(path string) {
	name := filepath.Base(path)
	removeUntouched(nodeDirname(path), func(one string) bool {
		return namedWithUUID(one, name+".lock.stale-") || namedWithUUID(one, name+".lock.steal.stale-")
	})
}

func deviceLoginLockLost(then string) error {
	return errors.New("the lock beside " + deviceLoginFileNamed + " is no longer this process's: it stopped for over " + hookkit.FormatJSNumber(deviceLoginStaleLockMs()/1000) + " s while it held it (a laptop asleep, a process stopped), and another process took it; " + then)
}

const lockLostThen = "this trade refreshes and keeps nothing, and the next one reads the login again"

func withDeviceLoginLock(ctx context.Context, path string, work func(held func() (bool, error)) error, options loginLockOptions) error {
	if err := deviceLoginDirectory(path); err != nil {
		return err
	}
	return withLoginLock(ctx, path, deviceLoginFileNamed, work, options)
}
