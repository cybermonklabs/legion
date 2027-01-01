//go:build !linux

package filetool

import "golang.org/x/sys/unix"

func renameNew(string, int, string) error { return unix.ENOSYS }
