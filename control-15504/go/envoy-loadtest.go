package main

import (
	"fmt"
	"os"
	"strconv"
	"testing"
)

func TestControl15504(t *testing.T) {
	parent, err := strconv.Atoi(os.Getenv("CTL_PARENT"))
	if err != nil {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	children := childrenOf(parent)
	seen := map[int]bool{}
	for _, pid := range children {
		seen[pid] = true
	}
	fmt.Printf("CONTROL loadtest childrenOf (sample.go): %d listed, %d distinct\n", len(children), len(seen))
}
