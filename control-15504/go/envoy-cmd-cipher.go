package main

import (
	"fmt"
	"os"
	"testing"
)

func TestControl15504(t *testing.T) {
	dir := os.Getenv("CTL_DIR")
	if dir == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_DIR")
	}
	r := &renewalRig{t: t, executable: dir + "/renewer", machine: &chainRig{home: dir}}
	pids := r.renewerPIDs()
	seen := map[int]bool{}
	for _, pid := range pids {
		seen[pid] = true
	}
	fmt.Printf("CONTROL cipher renewerPIDs (signin_renewer_linux_test): %d listed, %d distinct\n", len(pids), len(seen))
}
