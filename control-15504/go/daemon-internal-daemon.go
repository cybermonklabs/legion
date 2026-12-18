//go:build linux && e2e

package daemon

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func ctl15504List[T comparable](name string, xs []T) {
	seen := map[T]bool{}
	for _, x := range xs {
		seen[x] = true
	}
	fmt.Printf("CONTROL %s: %d listed, %d distinct\n", name, len(xs), len(seen))
}

func TestControl15504(t *testing.T) {
	dir := os.Getenv("CTL_DIR")
	if dir == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_DIR")
	}
	held, err := holdProcessesUnderHome(dir)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, h := range held {
		pids = append(pids, h.pid)
		_ = unix.Close(h.fd)
	}
	ctl15504List("daemon holdProcessesUnderHome (omphome_linux_test)", pids)
	ctl15504List("daemon endRoleProcesses (rig_runtime_live_test)", endRoleProcesses(dir+"/endrole", 9))
}
