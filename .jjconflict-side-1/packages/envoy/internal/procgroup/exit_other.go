//go:build !linux

package procgroup

import "os/exec"

// EndWithParent does nothing: this platform has no parent-death signal, so cmd's process runs on
// until it ends by itself where its parent ends without killing it.
func EndWithParent(*exec.Cmd) {}

// HoldExit holds nothing and answers false at once: this platform's wait cannot leave an exited
// child unreaped.
func HoldExit(int) bool { return false }
