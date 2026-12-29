//go:build !linux

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestStartFreshNeverStartsAFreshChildOffLinux(t *testing.T) {
	t.Parallel()
	refused := &os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.EPERM}
	var started int
	var retries []string
	_, err := StartFresh(func() *exec.Cmd {
		cmd := exec.Command("/bin/true")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}, func(*exec.Cmd) error {
		started++
		return refused
	}, func(err error) { retries = append(retries, err.Error()) })
	if started != 1 || len(retries) != 0 || !errors.Is(err, syscall.EPERM) || strings.Contains(err.Error(), "fresh child") {
		t.Errorf("a group start refused with EPERM off Linux made %d starts and the retries %q and returned %v, want 1 start, no retry and the start's own error", started, retries, err)
	}
}
