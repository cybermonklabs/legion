//go:build linux

package paneuser

import "golang.org/x/sys/unix"

// ancestorOpenFlag is what the walk above a path opens each directory with on Linux: O_PATH, a
// descriptor that names the directory and opens nothing of it, so the open asks no permission on
// the directory itself and the walk needs exactly the search permission (x) that resolving the
// path for os.Chown and os.Chmod needed (rolefile.OpenAncestor). It serves as the dirfd of the next
// openat and answers fstat, which is all the walk does with it; fchown and fchmod answer EBADF on
// one, so the last element, which the daemon owns, is opened for reading instead.
const ancestorOpenFlag = unix.O_PATH
