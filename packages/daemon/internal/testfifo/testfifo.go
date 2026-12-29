package testfifo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

type Fifo struct {
	path   string
	reader int
}

func Plant(t *testing.T, path string, perm uint32) *Fifo {
	t.Helper()
	scratch := filepath.Join(t.TempDir(), "control.fifo")
	if err := syscall.Mkfifo(scratch, 0o600); err != nil {
		t.Fatal(err)
	}
	control := &Fifo{path: scratch, reader: holdReader(t, scratch)}
	if shown := control.OpenedForWriting(t); shown != "" {
		t.Fatalf("a reader held on the fifo %s was shown %s before any writer opened it, so a reader held on a fifo cannot tell a write's open", scratch, shown)
	}
	writer, err := os.OpenFile(scratch, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if shown := control.OpenedForWriting(t); shown == "" {
		t.Fatalf("a reader held on the fifo %s was shown nothing of a writer's open and close, so a reader held on a fifo could see no write's open either", scratch)
	}
	if err := syscall.Mkfifo(path, perm); err != nil {
		t.Fatal(err)
	}
	held := &Fifo{path: path, reader: holdReader(t, path)}
	if shown := held.OpenedForWriting(t); shown != "" {
		t.Fatalf("the reader held on the fifo %s was shown %s before the code under test ran", path, shown)
	}
	return held
}

func (f *Fifo) OpenedForWriting(t *testing.T) string {
	t.Helper()
	fds := []unix.PollFd{{Fd: int32(f.reader), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, 0)
		if err == nil {
			break
		}
		if err != unix.EINTR {
			t.Fatalf("poll the reader held on the fifo %s: %v", f.path, err)
		}
	}
	if fds[0].Revents == 0 {
		var one [1]byte
		for {
			n, err := unix.Read(f.reader, one[:])
			switch {
			case err == unix.EINTR:
				continue
			case err == unix.EAGAIN:
				return "a writer that holds it open"
			case err != nil:
				t.Fatalf("read the reader held on the fifo %s: %v", f.path, err)
			case n > 0:
				return "POLLIN"
			}
			return ""
		}
	}
	var shown []string
	if fds[0].Revents&unix.POLLIN != 0 {
		shown = append(shown, "POLLIN")
	}
	if fds[0].Revents&unix.POLLHUP != 0 {
		shown = append(shown, "POLLHUP")
	}
	if rest := fds[0].Revents &^ (unix.POLLIN | unix.POLLHUP); rest != 0 {
		shown = append(shown, fmt.Sprintf("the events %#x", rest))
	}
	return strings.Join(shown, "|")
}

func holdReader(t *testing.T, path string) int {
	t.Helper()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("hold a reader on the fifo %s: %v", path, err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}
