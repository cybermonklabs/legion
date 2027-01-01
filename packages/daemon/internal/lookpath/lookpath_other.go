//go:build !linux

package lookpath

import (
	"os"
	"syscall"
)

func holdNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func readHeld(held *os.File) (*os.File, error) {
	return held, nil
}
