//go:build linux

package rolefile

import "golang.org/x/sys/unix"

func renameExclusiveAt(fromDir int, from string, toDir int, to string) error {
	return unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_NOREPLACE)
}

const ancestorFlag = unix.O_PATH
