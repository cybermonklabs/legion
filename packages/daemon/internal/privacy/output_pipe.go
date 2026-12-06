package privacy

import (
	"io"
	"syscall"

	"golang.org/x/sys/unix"
)

// Snapshot queued bytes without reading the pipe. A deciding private read also decides bytes
// already waiting in a full child pipe, not just rows the parent had room to insert. RawConn
// keeps the descriptor alive during ioctl; it never waits for a readable byte or a store call.
func outputQueuedBytes(input io.Reader) int64 {
	conn, ok := input.(syscall.Conn)
	if !ok {
		return 0
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0
	}
	var count int
	_ = raw.Control(func(fd uintptr) {
		if n, err := unix.IoctlGetInt(int(fd), outputBytesAvailable); err == nil {
			count = n
		}
	})
	return int64(count)
}
