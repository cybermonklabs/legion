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
	named, err := os.ReadFile(filepath.Join(filepath.Dir(self), "real-git"))
	if err != nil {
		os.Exit(126)
	}
	git := strings.TrimSuffix(string(named), "\n")
	for fd := 3; fd < 256; fd++ {
		syscall.Close(fd)
	}
	syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
	os.Exit(126)
}
