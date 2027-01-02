package testcapture

import (
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestCapturedStreamsDoNotDependOnAPipeCopyThatWaitDelayCanCut(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("no cat in this environment")
	}
	holdRead, holdWrite, err := os.Pipe()
	if err != nil {
		t.Fatalf("create grandchild hold pipe: %v", err)
	}
	doneRead, doneWrite, err := os.Pipe()
	if err != nil {
		_ = holdRead.Close()
		_ = holdWrite.Close()
		t.Fatalf("create grandchild exit pipe: %v", err)
	}
	var cmd *exec.Cmd
	t.Cleanup(func() {
		_ = doneWrite.Close()
		_ = holdWrite.Close()
		awaitExit := func() error {
			ctx, cancel := testwait.TeardownContext(t)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := doneRead.SetReadDeadline(deadline); err != nil {
				return err
			}
			_, err := io.Copy(io.Discard, doneRead)
			return err
		}
		if err := awaitExit(); err != nil {
			t.Errorf("wait for the grandchild to exit once its hold pipe closed: %v", err)
			if cmd.Process != nil {
				if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
					t.Errorf("kill the grandchild's process group: %v", err)
				}
				if err := awaitExit(); err != nil {
					t.Errorf("wait for the grandchild to exit once killed: %v", err)
				}
			}
		}
		_ = doneRead.Close()
		_ = holdRead.Close()
	})
	cmd = exec.CommandContext(testwait.Context(t), "/bin/sh", "-c",
		"cat <&3 &\necho 'captured stdout'\necho 'captured stderr' >&2\n")
	cmd.ExtraFiles = []*os.File{holdRead, doneWrite}
	cmd.WaitDelay = 50 * time.Millisecond
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, stderr, err := Run(t, cmd)
	if err != nil {
		t.Fatalf("Run returned %v, want nil (WaitDelay must not cut output capture)", err)
	}
	if stdout != "captured stdout\n" {
		t.Errorf("stdout is %q, want %q", stdout, "captured stdout\n")
	}
	if stderr != "captured stderr\n" {
		t.Errorf("stderr is %q, want %q", stderr, "captured stderr\n")
	}
}
