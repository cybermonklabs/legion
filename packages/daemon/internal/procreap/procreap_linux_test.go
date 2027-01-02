package procreap

import (
	"bufio"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestSignalsLiveDescendant(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", `sleep 300 & echo $!; wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	var child int
	if _, err := fmt.Fscan(bufio.NewReader(out), &child); err != nil {
		t.Fatal(err)
	}
	found, err := Descendants(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range found {
		if p.PID == child && p.Parent == cmd.Process.Pid && p.Live {
			if err := SignalDescendants(cmd.Process.Pid, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				list, err := Descendants(cmd.Process.Pid)
				if err != nil {
					t.Fatal(err)
				}
				live := false
				for _, q := range list {
					live = live || q.PID == child && q.Live
				}
				if !live {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("descendant remained alive after SIGTERM")
		}
	}
	t.Fatalf("child %d was not a live descendant of %d: %+v", child, cmd.Process.Pid, found)
}
