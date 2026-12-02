//go:build linux

package paneuser

import (
	"errors"

	"golang.org/x/sys/unix"
)

// ancestorOpenFlag is what the walk above a path opens each directory with on Linux: O_PATH, a
// descriptor that names the directory and opens nothing of it, so the open asks no permission on
// the directory itself and the walk needs exactly the search permission (x) that resolving the
// path for os.Chown and os.Chmod needed (rolefile.OpenAncestor). It serves as the dirfd of the next
// openat and answers fstat, which is all the walk does with it; fchown and fchmod answer EBADF on
// one, so the last element, which the daemon owns, is opened for reading instead.
const ancestorOpenFlag = unix.O_PATH

// renameNoReplace renames from to to, both under the directory descriptor parent, and takes the
// name only where it is free: renameat2's RENAME_NOREPLACE, which answers EEXIST where anything
// stands at to and so cannot overwrite what a pane left at an aside name (renameAsideNoFollow).
//
// Measured here on 2026-12-01, under the gVisor this tree's pods run (4.19.0-gvisor): renameat2
// with RENAME_NOREPLACE answers EINVAL whether the new name is free or taken, which is a kernel
// that has the call and not the flag, so the stat-then-rename runs there (renameUnlessThere); a
// plain renameat under that kernel moves a symlink itself, the aside name holding the link and
// what it points at untouched. The real kernel the live two-user proof runs on has the flag,
// where the window between the stat and the rename closes.
func renameNoReplace(parent int, from, to string) error {
	err := unix.Renameat2(parent, from, parent, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
		return renameUnlessThere(parent, from, to)
	}
	return err
}
