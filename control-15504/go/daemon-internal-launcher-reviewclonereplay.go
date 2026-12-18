package main

import (
	"fmt"
	"os"
	"testing"
)

func TestControl15504(t *testing.T) {
	if os.Getenv("CTL_PARENT") == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	fmt.Printf("CONTROL reviewclonereplay countContainer (product): %d processes\n", countContainer(map[int]bool{}))
}
