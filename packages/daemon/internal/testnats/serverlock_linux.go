//go:build linux

package testnats

import (
	"errors"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// externalLockName is the abstract unix socket that is the external server at url's lock: one
// socket of a network namespace holds the name at a time, whatever each binary's TMPDIR or /tmp,
// and the name is free once its holder closes it or ends.
func externalLockName(url string) string { return "@" + lockKey(url) }

// tryLockExternal takes the lock name, and reports held when another socket has it.
func tryLockExternal(name string) (release func(), held bool, err error) {
	listener, err := net.Listen("unix", name)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() { _ = listener.Close() }, false, nil
}

// renameNoReplace renames from to to, and fails with EEXIST when anything is at to.
func renameNoReplace(from, to string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}
