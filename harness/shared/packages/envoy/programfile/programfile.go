package programfile

import (
	"io"
	"os"
	"slices"
	"syscall"
)

type WriteOption uint8

// RespectUmask leaves an existing file's mode alone and filters a new file's mode by the umask.
const RespectUmask WriteOption = 1

func Write(name string, flag int, perm os.FileMode, content io.Reader, options ...WriteOption) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|flag, perm)
	if err != nil {
		return err
	}
	if !slices.Contains(options, RespectUmask) {
		if err := file.Chmod(perm); err != nil {
			_ = file.Close()
			return err
		}
	}
	if _, err := io.Copy(file, content); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func Append(name string, content io.Reader) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, content); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
