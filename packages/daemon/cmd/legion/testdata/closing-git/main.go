// Command closing-git is a compiled host's git wrapper, for the git wrapper's tests (git_test.go,
// gitStandIn): it closes every descriptor from 3 to 255, as Python's subprocess, Node's spawn and
// sudo do, and then runs the git that the file `real-git` beside it names. A test runs a copy of
// it, and writes `real-git` beside the copy (closingGit).
package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	self, err := os.Executable()
	if err != nil {
		os.Exit(126)
	}
	// syscall, not os.ReadFile: an os.File starts the runtime's poller, whose epoll descriptor the
	// loop below then closes, and the runtime dies of "netpoll failed" (EBADF) before the exec.
	fd, err := syscall.Open(filepath.Join(filepath.Dir(self), "real-git"), syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		os.Exit(126)
	}
	named := make([]byte, 4096)
	n, err := syscall.Read(fd, named)
	if err != nil {
		os.Exit(126)
	}
	git := strings.TrimSuffix(string(named[:n]), "\n")
	for fd := 3; fd < 256; fd++ {
		syscall.Close(fd)
	}
	syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
	os.Exit(126)
}
