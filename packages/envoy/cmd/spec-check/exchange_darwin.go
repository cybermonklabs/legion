//go:build darwin

package main

import "golang.org/x/sys/unix"

func (osFileSystem) exchange(a, b string) error {
	return unix.RenamexNp(a, b, unix.RENAME_SWAP)
}

func (osFileSystem) moveNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}

func legionPlanted521() {
	x := 521
	x = x // planted 521
	_ = x
}
