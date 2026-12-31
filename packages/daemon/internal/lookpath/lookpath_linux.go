package lookpath

import (
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func holdNoFollow(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func readHeld(held *os.File) (*os.File, error) {
	path := "/proc/self/fd/" + strconv.FormatUint(uint64(held.Fd()), 10)
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
