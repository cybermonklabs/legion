//go:build linux

package rolefile

import "golang.org/x/sys/unix"

// renameExclusive is renameat2 with RENAME_NOREPLACE. Under the pods' gVisor (4.19.0-gvisor) a
// volume its gofer serves (9p), as an issue pod's /legion is, answers it EINVAL whether the new
// name is free or taken; the sandbox's own tmpfs and overlay take the flag.
func renameExclusive(dirfd int, from, to string) error {
	return unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
}
