//go:build linux || darwin

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// with the system's rename that answers EEXIST where anything stands at to (renameExclusive).
// Where the file system refuses that rename's flag, it runs RenameUnlessThere, which answers EEXIST
// where its stat finds something at to and replaces something made there between its stat and its
// rename; the caller takes that window. The real kernel the live two-user proof runs on has the
// flag, where the window between the stat and the rename closes.
func RenameNoReplace(dirfd int, from, to string) error {
	return renameNoReplace(dirfd, from, to, renameExclusive)
}

// The first attempt is an argument so a test can give the refusal, since CI's file systems take
// the flag. errors.ErrUnsupported is ENOSYS, ENOTSUP and EOPNOTSUPP, each with its own system's
// number (syscall.Errno.Is).
func renameNoReplace(dirfd int, from, to string, exclusive func(dirfd int, from, to string) error) error {
	err := exclusive(dirfd, from, to)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}
