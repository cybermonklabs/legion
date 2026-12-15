//go:build darwin

package rolefile

import "golang.org/x/sys/unix"

// renameExclusive is renameatx_np with RENAME_EXCL.
func renameExclusive(dirfd int, from, to string) error {
	return unix.RenameatxNp(dirfd, from, dirfd, to, unix.RENAME_EXCL)
}
