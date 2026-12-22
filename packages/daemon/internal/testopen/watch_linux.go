// Package testopen tells a test whether the code it ran opened a path. Linux's inotify reports
// every open of a watched file or directory (IN_OPEN), whether or not a read of it then succeeds,
// so a check that a path was never opened rests on the kernel's record rather than on what the
// code under test did with an error.
package testopen

import (
	"errors"
	"syscall"
	"testing"
)

// Watch watches each of paths for opens until t ends, and answers a function that reports whether
// any of them was opened since the watch began or since that function last answered true. Each
// path must exist when the watch begins.
func Watch(t testing.TB, paths ...string) func() bool {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	for _, path := range paths {
		if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_OPEN); err != nil {
			t.Fatalf("watch %s for opens: %v", path, err)
		}
	}
	return func() bool {
		t.Helper()
		buf := make([]byte, 4096)
		opened := false
		for {
			n, err := syscall.Read(fd, buf)
			switch {
			case errors.Is(err, syscall.EINTR):
				continue
			case errors.Is(err, syscall.EAGAIN):
				return opened
			case err != nil:
				t.Fatalf("read the inotify events: %v", err)
			case n == 0:
				return opened
			}
			opened = true
		}
	}
}
