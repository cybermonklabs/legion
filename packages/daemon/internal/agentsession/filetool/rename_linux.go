package filetool

import "golang.org/x/sys/unix"

func renameNew(temp string, dir int, base string) error {
	return unix.Renameat2(unix.AT_FDCWD, temp, dir, base, unix.RENAME_NOREPLACE)
}
