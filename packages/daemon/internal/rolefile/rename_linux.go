//go:build linux

package rolefile

import (
	"errors"

	"golang.org/x/sys/unix"
)

// RenameNoReplace renames from to to, both under the directory dirfd (unix.AT_FDCWD for paths),
// and takes the name only where it is free: renameat2's RENAME_NOREPLACE, which answers EEXIST
// where anything stands at to and so overwrites nothing there.
//
// Measured under the gVisor this tree's pods run (4.19.0-gvisor): on a volume gVisor's gofer
// serves (9p), as an issue pod's /legion is, renameat2 with RENAME_NOREPLACE answers EINVAL
// whether the new name is free or taken, by path and under a directory descriptor, which is a
// file system that has the call and not the flag, so the stat-then-rename runs there
// (RenameUnlessThere); on the sandbox's own tmpfs and overlay the flag works. A plain renameat
// under that kernel moves a symlink itself, the new name holding the link and what it points at
// untouched. The real kernel the live two-user proof runs on has the flag, where the window
// between the stat and the rename closes.
func RenameNoReplace(dirfd int, from, to string) error {
	err := unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
		return RenameUnlessThere(dirfd, from, to)
	}
	return err
}
