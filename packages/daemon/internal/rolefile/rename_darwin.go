//go:build darwin

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// and takes the name only where it is free: renameatx_np's RENAME_EXCL, which answers EEXIST where
// anything stands at to. A file system without the flag answers ENOTSUP, and the stat-then-rename
// runs there (RenameUnlessThere).
func RenameNoReplace(dirfd int, from, to string) error {
	err := unix.RenameatxNp(dirfd, from, dirfd, to, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}
