//go:build darwin

package rolefile

import "golang.org/x/sys/unix"

func renameExclusiveAt(fromDir int, from string, toDir int, to string) error {
	return unix.RenameatxNp(fromDir, from, toDir, to, unix.RENAME_EXCL)
}

const ancestorFlag = 0
