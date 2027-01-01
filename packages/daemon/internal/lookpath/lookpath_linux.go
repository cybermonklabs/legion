package lookpath

import (
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func holdNoFollow(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// readHeld opens the held file again for reading. The reopened file, and so each error of its
// open or of a later read, names the file the descriptor holds, not the /proc path it opens.
func readHeld(held *os.File) (*os.File, error) {
	path := "/proc/self/fd/" + strconv.FormatUint(uint64(held.Fd()), 10)
	for {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: held.Name(), Err: err}
		}
		return os.NewFile(uintptr(fd), held.Name()), nil
	}
}
