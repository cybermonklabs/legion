package main

import (
	"os"
	"syscall"
)

func main() {
	for fd := 3; fd < 256; fd++ {
		syscall.Close(fd)
	}
	self, err := os.Executable()
	if err != nil {
		os.Exit(126)
	}
	// The test writes the absolute real Git path beside this copy of the fixture.
	target, err := os.ReadFile(self + ".target")
	if err != nil || len(target) == 0 || target[0] != '/' {
		os.Exit(126)
	}
	git := string(target)
	syscall.Exec(git, append([]string{git}, os.Args[1:]...), os.Environ())
	os.Exit(126)
}
