//go:build linux

package rolefile

import "golang.org/x/sys/unix"

// Measured under the gVisor this tree's pods run (4.19.0-gvisor): on a volume gVisor's gofer
// serves (9p), as an issue pod's /legion is, renameat2 with RENAME_NOREPLACE answers EINVAL
// whether the new name is free or taken, by path and under a directory descriptor; on the
// sandbox's own tmpfs and overlay the flag works. A plain renameat under that kernel moves a
// symlink itself, the new name holding the link and what it points at untouched.
func renameExclusive(dirfd int, from, to string) error {
	return unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
}
