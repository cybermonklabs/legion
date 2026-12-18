package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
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
	// childrenOfThisProcess reads this process's own children: 300 idle ones, named under dir.
	var children []*exec.Cmd
	defer func() {
		for _, child := range children {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for range 300 {
		child := exec.Command(dir+"/bin/sleep", "100000")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, child)
	}
	ctl15504List("cmd/legion childrenOfThisProcess (worker_shim_host_end_test)", childrenOfThisProcess(t, dir+"/bin"))
	ctl15504List("cmd/legion killProcessesRunning (workspace_init_test)", killProcessesRunning(t, dir+"/killme"))
}
