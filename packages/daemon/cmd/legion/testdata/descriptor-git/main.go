// Command descriptor-git is a stand-in for the real git, for the git wrapper's tests
// (git_commit_test.go, gitStandIn). For a `commit` whose last -F or -t value is /dev/stdin or
// /dev/fd/<n>, it reads descriptor 0 or n itself, from its current offset to its end, as macOS's
// open of that path does, and prints one JSON object: its arguments, that value, the descriptor,
// the device and inode of the descriptor's file, and what it read. It runs every other command, the
// wrapper's reads among them, with the real git that STAND_IN_REAL_GIT names.
package main

import (
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] != "commit" {
		git := os.Getenv("STAND_IN_REAL_GIT")
		syscall.Exec(git, append([]string{git}, args...), os.Environ())
		os.Exit(126)
	}
	file := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-F" || args[i] == "-t" {
			file = args[i+1]
		}
	}
	descriptor := -1
	if file == "/dev/stdin" {
		descriptor = 0
	} else if n, err := strconv.Atoi(strings.TrimPrefix(file, "/dev/fd/")); err == nil && strings.HasPrefix(file, "/dev/fd/") {
		descriptor = n
	}
	read := []byte{}
	var device, inode uint64
	if descriptor >= 0 {
		var stat syscall.Stat_t
		if err := syscall.Fstat(descriptor, &stat); err != nil {
			os.Exit(1)
		}
		device, inode = uint64(stat.Dev), uint64(stat.Ino)
		var err error
		if read, err = io.ReadAll(os.NewFile(uintptr(descriptor), file)); err != nil {
			os.Exit(1)
		}
	}
	json.NewEncoder(os.Stdout).Encode(struct {
		Args          []string
		File          string
		Descriptor    int
		Device, Inode uint64
		Read          string
	}{args, file, descriptor, device, inode, string(read)})
}
