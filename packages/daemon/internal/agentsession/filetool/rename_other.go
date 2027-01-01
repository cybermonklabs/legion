//go:build !linux

package filetool

import "golang.org/x/sys/unix"

const inspectFlags = unix.O_RDONLY | unix.O_NONBLOCK

func renameNew(string, int, string) error { return unix.ENOSYS }
