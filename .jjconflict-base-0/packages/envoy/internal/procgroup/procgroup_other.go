//go:build !unix

package procgroup

import (
	"os"
	"os/exec"
)

// Prepare does nothing on a platform that is not Unix: the end of cmd's context kills its process
// alone, exec.CommandContext's own default.
func Prepare(*exec.Cmd) {}

func Kill(pid int) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}

// Leads is false: a platform that is not Unix has no process group for cmd to lead.
func Leads(*exec.Cmd) bool { return false }

// KillLeft does nothing: there is no group, and once the child has been waited for its pid may
// name another process.
func KillLeft(int) {}
