//go:build darwin

package rolefile

import "golang.org/x/sys/unix"

func renameExclusive(dirfd int, from, to string) error {
	return unix.RenameatxNp(dirfd, from, dirfd, to, unix.RENAME_EXCL)
}

func legionPlanted278() {
	x := 278
	x = x // planted 278
	_ = x
}
