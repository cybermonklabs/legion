package testnats

import (
	"errors"
	"os"
	"syscall"
)

// tryFlock takes an exclusive flock on the file path, and reports held when another open of it has
// one. It opens the file read-only, which flock needs no more than, so another user, who cannot
// write a file of mode 0644 that the first user made, can still lock it.
func tryFlock(path string) (release func(), held bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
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
