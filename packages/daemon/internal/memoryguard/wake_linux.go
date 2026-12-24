//go:build linux

package memoryguard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func watchModified(path string) (*fileWatch, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, os.NewSyscallError("inotify_init1", err)
	}
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_MODIFY); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("inotify_add_watch %s: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), "inotify "+path)
	modified := make(chan struct{}, 1)
	w := &fileWatch{modified: modified, stop: func() { _ = file.Close() }}
	go readModified(file, modified, w)
	return w, nil
}

func readModified(file io.Reader, modified chan<- struct{}, w *fileWatch) {
	defer close(modified)
	defer func() {
		if p := recover(); p != nil {
			w.err = errors.New(panicReason("panic", p))
		}
	}()
	buf := make([]byte, 4096)
	for {
		n, err := file.Read(buf)
		if err != nil {
			w.err = err
			return
		}
		select {
		case modified <- struct{}{}:
		default:
		}
		if watchIgnored(buf[:n]) {
			w.err = errWatchIgnored
			return
		}
	}
}

func watchIgnored(events []byte) bool {
	for len(events) >= unix.SizeofInotifyEvent {
		if binary.NativeEndian.Uint32(events[4:8])&unix.IN_IGNORED != 0 {
			return true
		}
		size := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[12:16]))
		if size > len(events) {
			return false
		}
		events = events[size:]
	}
	return false
}
