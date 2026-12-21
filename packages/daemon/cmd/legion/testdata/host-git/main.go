// Command host-git is a compiled host's git wrapper, for the git wrapper's tests (git_test.go,
// gitStandIn): it writes a line to `runs` beside itself on each run, and runs the first git on PATH
// that is not itself (os.SameFile), as a compiled multiplexer of a host does. A test runs a copy of
// it, so `runs` is beside the copy.
package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func main() {
	self, err := os.Executable()
	if err != nil {
		os.Exit(126)
	}
	if f, err := os.OpenFile(filepath.Join(filepath.Dir(self), "runs"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.WriteString("run\n")
		f.Close()
	}
	selfInfo, err := os.Stat(self)
	if err != nil {
		os.Exit(126)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		git := filepath.Join(dir, "git")
		info, err := os.Stat(git)
		if dir == "" || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || os.SameFile(info, selfInfo) {
			continue
		}
		syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
		os.Exit(126)
	}
	os.Exit(127)
}
