//go:build !linux

package testnats

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// externalLockName is the file in /tmp whose flock is the external server at url's lock: darwin
// has no abstract unix sockets.
func externalLockName(url string) string { return filepath.Join("/tmp", lockKey(url)+".lock") }

// tryLockExternal takes the lock name, and reports held when another open of it has one.
func tryLockExternal(name string) (release func(), held bool, err error) { return tryFlock(name) }

// renameNoReplace renames from to to, and fails with EEXIST when anything is at to.
func renameNoReplace(from, to string) error {
	if err := unix.RenamexNp(from, to, unix.RENAME_EXCL); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}
