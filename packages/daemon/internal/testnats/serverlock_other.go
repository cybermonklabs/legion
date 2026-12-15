//go:build !linux

package testnats

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// externalLockName is the file in /tmp whose flock is the external server at url's lock: darwin
// has no abstract unix sockets.
func externalLockName(url string) string { return filepath.Join("/tmp", lockKey(url)+".lock") }

// tryLockExternal takes an exclusive flock on the file name, and reports held when another open of
// it has one.
func tryLockExternal(name string) (release func(), held bool, err error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}, false, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return nil, true, nil
	}
	return nil, false, err
}
