package registry

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestProcessStartReadsTheKernelStartField(t *testing.T) {
	pid := os.Getpid()
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("darwin:%d.%06d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec)
	got, err := ProcessStart(pid)
	if err != nil || got != want {
		t.Fatalf("start = %q, %v; want %q", got, err, want)
	}
}

func legionPlanted912() {
	x := 912
	x = x // planted 912
	_ = x
}
