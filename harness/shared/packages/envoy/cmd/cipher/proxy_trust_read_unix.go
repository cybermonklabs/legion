//go:build unix

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"syscall"
)

var errTrustStreamTooLong = errors.New("sends more than the bound")

var (
	trustSourceOpen  = syscall.Open
	trustSourceFstat = syscall.Fstat
)

func retryOnEINTR(fn func() error) error {
	for {
		if err := fn(); err != syscall.EINTR {
			return err
		}
	}
}

func openNoWait(path string) (*os.File, bool, int64, error) {
	f, st, err := openNoWaitAs(path, 0)
	if err != nil {
		return nil, false, 0, err
	}
	return f, st.Mode&syscall.S_IFMT == syscall.S_IFREG, st.Size, nil
}

func openDirNoWait(dir string) (*os.File, error) {
	f, _, err := openNoWaitAs(dir, syscall.O_DIRECTORY)
	return f, err
}

func openNoWaitAs(path string, flags int) (*os.File, syscall.Stat_t, error) {
	var fd int
	var st syscall.Stat_t
	err := retryOnEINTR(func() error {
		var err error
		fd, err = trustSourceOpen(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC|flags, 0)
		return err
	})
	if err != nil {
		return nil, st, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := retryOnEINTR(func() error { return trustSourceFstat(fd, &st) }); err != nil {
		syscall.Close(fd)
		return nil, st, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd)
		return nil, st, &os.PathError{Op: "setnonblock", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), st, nil
}

func readTrustSource(path string) ([]byte, error) {
	f, regular, size, err := openNoWait(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var data bytes.Buffer
	if regular {
		data.Grow(int(size) + bytes.MinRead)
		_, err := data.ReadFrom(f)
		return data.Bytes(), err
	}
	if _, err := data.ReadFrom(io.LimitReader(f, proxyCertFileMaxBytes+1)); err != nil {
		return nil, err
	}
	if data.Len() > proxyCertFileMaxBytes {
		return nil, errTrustStreamTooLong
	}
	return data.Bytes(), nil
}
