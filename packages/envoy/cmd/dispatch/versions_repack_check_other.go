//go:build !linux

package main

import "os/exec"

// repackSocketPathMax is the longest unix socket path held on a system other than Linux: macOS's
// sun_path holds 104 bytes with the terminating zero, a cap safe wherever it holds at least that
// (docs/testing/unix-sockets-in-go-tests.md).
const repackSocketPathMax = 103

// startRepackServer starts the repack check's own postgres. No parent-death signal exists here, so
// a run that is killed leaves its server running until someone stops it; the next run deletes its
// directory only once that server is gone.
func startRepackServer(server *exec.Cmd) error {
	return server.Start()
}
