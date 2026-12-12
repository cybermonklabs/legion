//go:build unix

package cmdtest

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// FullPipe opens a pipe, fills its buffer and returns both ends: a write to write blocks until the
// test reads from read. Given as a child's standard error, it holds the child at its next write
// there for as long as the test does not read, so a test can act on the child while it still runs
// past a point it would otherwise leave at once. Both ends close when the test ends; read stays
// open until then, since a child writing to a pipe with no reader would die of SIGPIPE.
func FullPipe(t testing.TB) (read, write *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("open a pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = read.Close()
		_ = write.Close()
	})
	raw, err := write.SyscallConn()
	if err != nil {
		t.Fatalf("fill the pipe: %v", err)
	}
	var full error
	if err := raw.Write(func(fd uintptr) bool {
		// A write of up to PIPE_BUF bytes is all or nothing, so a page that no longer fits leaves
		// room that single bytes then take, until not even one fits.
		if full = writeUntilRefused(int(fd), 4096); errors.Is(full, syscall.EAGAIN) {
			full = writeUntilRefused(int(fd), 1)
		}
		return true
	}); err != nil {
		t.Fatalf("fill the pipe: %v", err)
	}
	if !errors.Is(full, syscall.EAGAIN) {
		t.Fatalf("fill the pipe: %v", full)
	}
	return read, write
}

// writeUntilRefused writes size bytes at a time to fd, a descriptor in non-blocking mode, until a
// write fails, and returns that failure: EAGAIN once fd takes no more.
func writeUntilRefused(fd, size int) error {
	chunk := make([]byte, size)
	for {
		if _, err := syscall.Write(fd, chunk); err != nil {
			return err
		}
	}
}
