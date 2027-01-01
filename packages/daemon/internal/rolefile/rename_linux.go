//go:build linux

package rolefile

import "golang.org/x/sys/unix"

func renameExclusive(dirfd int, from, to string) error {
	return unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
}

const ancestorFlag = unix.O_PATH
