package eventlinetest

import (
	"errors"
	"os"
	"syscall"
)

// FullPipe is a pipe whose write end holds as many bytes as the pipe takes, so each later write to
// it waits while its read end, which the caller keeps open, is not read: a standard error that
// takes nothing, for a process that makes it its os.Stderr before eventline.Start.
func FullPipe() (read, write *os.File, err error) {
	if read, write, err = os.Pipe(); err != nil {
		return nil, nil, err
	}
	raw, err := write.SyscallConn()
	if err != nil {
		return nil, nil, err
	}
	fill := make([]byte, 1<<20)
	var failed error
	// os.Pipe's ends do not block, so a write the pipe has no room for fails with EAGAIN. Writes
	// of one byte take the room a larger write's last page left.
	if err := raw.Control(func(fd uintptr) {
		for _, size := range []int{len(fill), 1} {
			for failed == nil {
				_, err := syscall.Write(int(fd), fill[:size])
				if errors.Is(err, syscall.EAGAIN) {
					break
				}
				if err != nil && !errors.Is(err, syscall.EINTR) {
					failed = err
				}
			}
		}
	}); err != nil {
		return nil, nil, err
	}
	return read, write, failed
}
