package leakguard_test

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
	processes, err := processesOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, p := range processes {
		seen[p.pid] = true
	}
	fmt.Printf("CONTROL leakguard processesOf (prepush_census_test): %d listed, %d distinct\n", len(processes), len(seen))
}
