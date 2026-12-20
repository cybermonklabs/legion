package toolwrap

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// startDroppingAmbient starts cmd from a thread with no ambient capabilities. A tool switched to
// another user from a nonzero user keeps its ambient capabilities across exec, CAP_SETUID among
// them where the executor holds it, and could switch back to the executor's user; permitted and
// effective capabilities that are not ambient end at the exec of the tool, which holds no file
// capabilities. The ambient set is per thread, so the clear and the fork share one locked thread.
func startDroppingAmbient(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("clear ambient capabilities: %w", err)
	}
	return cmd.Start()
}
