package filetool

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const renameNoReplaceCall = "renameat2(RENAME_NOREPLACE)"

func renameNoReplace(dir int, from, to string) error {
	return unix.Renameat2(dir, from, dir, to, unix.RENAME_NOREPLACE)
}

func noReplaceUnsupported(err error) bool {
	return errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP)
}

func openRegular(t target, flags int, singleLink bool) (*os.File, fileState, error) {
	var state fileState
	fd, err := unix.Openat(t.dir.fd(), t.base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, state, fmt.Errorf("inspect %q without following its final entry: %w", t.name, err)
	}
	handle := os.NewFile(uintptr(fd), t.name)
	defer handle.Close()
	if state, err = regularState(t, handle, singleLink); err != nil {
		return nil, fileState{}, err
	}
	f, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", handle.Fd()), flags, 0)
	if err != nil {
		return nil, fileState{}, fmt.Errorf("open %q: %w", t.name, err)
	}
	return f, state, nil
}
