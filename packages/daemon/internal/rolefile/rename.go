//go:build linux || darwin

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// and takes the name only where it is free: the system's rename that answers EEXIST where anything
// stands at to (renameExclusive), or RenameUnlessThere where the file system refuses its flag.
func RenameNoReplace(dirfd int, from, to string) error {
	return renameNoReplace(dirfd, from, to, renameExclusive)
}

// renameNoReplace is RenameNoReplace with exclusive as its first attempt.
func renameNoReplace(dirfd int, from, to string, exclusive func(dirfd int, from, to string) error) error {
	err := exclusive(dirfd, from, to)
	// ENOTSUP and EOPNOTSUPP are one errno on Linux and two on darwin.
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}
