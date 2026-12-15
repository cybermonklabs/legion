package testnats

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// tryFlock takes an exclusive flock on the regular file path, and reports held when another open of
// it has one. It opens the file read-only, which flock on a local file system needs no more than,
// and gives it mode 0644 whatever the umask it was made under, so another user can open it to lock
// it. It opens without blocking, so a FIFO at path is refused rather than waited on.
func tryFlock(path string) (release func(), held bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|syscall.O_NONBLOCK, 0o644)
	if err != nil {
		return nil, false, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file: its mode is %v", path, info.Mode())
	}
	if err == nil {
		// Another user's file is that user's to set, and was set when it was made.
		if err = f.Chmod(0o644); errors.Is(err, fs.ErrPermission) {
			err = nil
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}, false, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
		return nil, true, nil
	}
	return nil, false, err
}
