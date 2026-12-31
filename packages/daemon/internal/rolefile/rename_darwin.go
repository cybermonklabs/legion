//go:build darwin

package rolefile

import "golang.org/x/sys/unix"

func renameExclusive(dirfd int, from, to string) error {
	return unix.RenameatxNp(dirfd, from, dirfd, to, unix.RENAME_EXCL)
}

const ancestorFlag = 0
