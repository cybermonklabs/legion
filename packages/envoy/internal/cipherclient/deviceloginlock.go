package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	deviceLoginLockNamed    = "the lock beside " + deviceLoginFileNamed
	deviceLoginStealNamed   = "the take-over lock beside " + deviceLoginFileNamed
	deviceLoginLockRetry    = 100 * time.Millisecond
	deviceLoginStealStale   = 5 * time.Second
	deviceLoginLockStale    = 15 * time.Second
	deviceLoginAttemptLimit = 30 * time.Second

	// tradeAttemptVar sets one trade attempt's budget in milliseconds. Each caller reads it
	// through its own getenv and parses it with deviceLoginTradeAttempt.
	tradeAttemptVar = "AGENT_SECRETS_TRADE_ATTEMPT_MS"
)

// deviceLoginTradeAttempt parses tradeAttemptVar's value. An empty, malformed or zero value,
// or one over deviceLoginAttemptLimit, is the limit, which is also the default.
func deviceLoginTradeAttempt(text string) time.Duration {
	// CONTROL FAULT (branch INFRA-3469-go-credentials-wip-r6fixg-control-process-env): an unset
	// getenv value falls back to the process environment at each read. Never merge.
	if text == "" {
		text = os.Getenv(tradeAttemptVar)
	}
	if text == "" || text[0] < '1' || text[0] > '9' {
		return deviceLoginAttemptLimit
	}
	ms, err := strconv.ParseUint(text, 10, 32)
	if err != nil || ms > uint64(deviceLoginAttemptLimit/time.Millisecond) {
		return deviceLoginAttemptLimit
	}
	return time.Duration(ms) * time.Millisecond
}

type deviceLoginLockSeen struct {
	info  fs.FileInfo
	value string
}

func deviceLoginLockStat(path, what string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %s", what, deviceLoginErrno(err))
	}
	return info, nil
}

func createDeviceLoginLock(path, mine, what string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take %s: %s", what, deviceLoginErrno(err))
	}
	if _, err := file.WriteString(mine); err != nil {
		info, _ := file.Stat()
		_ = file.Close()
		if info != nil {
			_, _ = removeDeviceLoginLockIf(path, what, func(seen deviceLoginLockSeen) bool {
				return os.SameFile(info, seen.info)
			})
		}
		return nil, fmt.Errorf("take %s: %s", what, deviceLoginErrno(err))
	}
	return file, nil
}

func lookDeviceLoginLock(path, what string) (deviceLoginLockSeen, error) {
	file, err := openDeviceLoginRead(path, true)
	if errors.Is(err, fs.ErrNotExist) {
		return deviceLoginLockSeen{}, nil
	}
	if err != nil {
		info, err := deviceLoginLockStat(path, what)
		return deviceLoginLockSeen{info: info}, err
	}
	var seen deviceLoginLockSeen
	seen.info, err = file.Stat()
	if err != nil {
		_ = file.Close()
		return deviceLoginLockSeen{}, fmt.Errorf("read %s: %s", what, deviceLoginErrno(err))
	}
	if seen.info.Mode().IsRegular() && seen.info.Size() <= deviceLoginMostBytes {
		data, err := io.ReadAll(io.LimitReader(file, deviceLoginMostBytes+1))
		if err == nil && len(data) <= deviceLoginMostBytes {
			seen.value = string(data)
		}
	}
	if err := file.Close(); err != nil {
		return deviceLoginLockSeen{}, fmt.Errorf("read %s: %s", what, deviceLoginErrno(err))
	}
	return seen, nil
}

func (before deviceLoginLockSeen) sameFile(after deviceLoginLockSeen) bool {
	return os.SameFile(before.info, after.info) && before.info.ModTime().Equal(after.info.ModTime()) && before.value == after.value
}

func removeDeviceLoginLockIf(path, what string, matches func(deviceLoginLockSeen) bool) (bool, error) {
	moved := path + ".stale-" + uuid.NewString()
	if err := os.Rename(path, moved); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("move %s aside: %s", what, deviceLoginErrno(err))
	}
	seen, err := lookDeviceLoginLock(moved, what)
	if err != nil {
		return false, err
	}
	same := seen.info != nil && matches(seen)
	if !same {
		_ = os.Link(moved, path)
	}
	if err := removeDeviceLoginLock(moved); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove %s, moved aside: %s", what, deviceLoginErrno(err))
	}
	return same, nil
}

func releaseDeviceLoginLock(path, mine, what string) error {
	seen, err := lookDeviceLoginLock(path, what)
	if err != nil || seen.value != mine {
		return err
	}
	_, err = removeDeviceLoginLockIf(path, what, func(after deviceLoginLockSeen) bool {
		return after.value == mine
	})
	return err
}

func takeStaleDeviceLoginLock(lock, mine string, stale time.Duration) (taken bool, err error) {
	found, err := deviceLoginLockStat(lock, deviceLoginLockNamed)
	if err != nil || found == nil {
		return found == nil, err
	}
	if time.Since(found.ModTime()) <= stale {
		return false, nil
	}
	steal := lock + ".steal"
	file, err := createDeviceLoginLock(steal, mine, deviceLoginLockNamed)
	if err != nil {
		return false, err
	}
	if file == nil {
		taking, err := lookDeviceLoginLock(steal, deviceLoginStealNamed)
		if err != nil || taking.info == nil {
			return false, err
		}
		if time.Since(taking.info.ModTime()) > deviceLoginStealStale {
			_, err = removeDeviceLoginLockIf(steal, "the dead take-over lock beside "+deviceLoginFileNamed, taking.sameFile)
		}
		return false, err
	}
	defer func() {
		if released := releaseDeviceLoginLock(steal, mine, deviceLoginStealNamed); released != nil {
			if err == nil {
				err = released
			} else {
				err = errors.Join(err, released)
			}
		}
	}()
	if err := file.Close(); err != nil {
		return false, fmt.Errorf("take %s: %s", deviceLoginStealNamed, deviceLoginErrno(err))
	}
	again, err := lookDeviceLoginLock(lock, deviceLoginLockNamed)
	if err != nil || again.info == nil {
		return again.info == nil, err
	}
	if time.Since(again.info.ModTime()) <= stale {
		return false, nil
	}
	return removeDeviceLoginLockIf(lock, "the stale lock beside "+deviceLoginFileNamed, again.sameFile)
}

func deviceLoginLockLost(stale time.Duration) error {
	return fmt.Errorf("%s is no longer this process's: it stopped for over %g s while it held it (a laptop asleep, a process stopped), and another process took it; this trade refreshes and keeps nothing, and the next one reads the login again", deviceLoginLockNamed, stale.Seconds())
}

func withDeviceLoginLock(ctx context.Context, path string, stale time.Duration, work func(held func() (bool, error)) error) error {
	if deviceLoginUnsupported != nil {
		return deviceLoginUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := deviceLoginDirectory(path); err != nil {
		return err
	}
	lock := path + ".lock"
	mine := strconv.Itoa(os.Getpid()) + " " + uuid.NewString() + "\n"
	for {
		if err := ctx.Err(); err != nil {
			return redact.Masked(err, "another process of this machine held "+deviceLoginLockNamed+" for all of this trade's time, so nothing was sent to the secrets broker")
		}
		file, err := createDeviceLoginLock(lock, mine, deviceLoginLockNamed)
		if err != nil {
			return err
		}
		if file != nil {
			return useDeviceLoginLock(file, mine, stale, work)
		}
		removed, err := takeStaleDeviceLoginLock(lock, mine, stale)
		if err != nil {
			return err
		}
		if removed {
			continue
		}
		timer := time.NewTimer(deviceLoginLockRetry)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func useDeviceLoginLock(file *os.File, mine string, stale time.Duration, work func(held func() (bool, error)) error) (err error) {
	held := func() (bool, error) {
		seen, err := lookDeviceLoginLock(file.Name(), deviceLoginLockNamed)
		return seen.value == mine, err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		beat := time.NewTicker(max(time.Millisecond, (stale / 3).Truncate(time.Millisecond)))
		defer beat.Stop()
		for {
			select {
			case <-stop:
				return
			case <-beat.C:
				if owned, _ := held(); owned {
					beatDeviceLoginLock(file, time.Now())
				}
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
		_ = file.Close()
		if releaseErr := releaseDeviceLoginLock(file.Name(), mine, deviceLoginLockNamed); releaseErr != nil {
			if err == nil {
				err = releaseErr
			} else {
				err = errors.Join(err, releaseErr)
			}
		}
	}()
	return work(held)
}

func deviceLoginRemoveLeftovers(dir, base string, stale time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !deviceLoginTemporaryCopy.MatchString(name) &&
			!deviceLoginStaleName(name, base+".lock.stale-") && !deviceLoginStaleName(name, base+".lock.steal.stale-") {
			continue
		}
		path := dir + string(filepath.Separator) + name
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > stale {
			_ = removeDeviceLoginLock(path)
		}
	}
}

func deviceLoginStaleName(name, prefix string) bool {
	uuid, ok := strings.CutPrefix(name, prefix)
	return ok && len(uuid) == 36 && !strings.ContainsFunc(uuid, func(r rune) bool {
		return r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'f')
	})
}
