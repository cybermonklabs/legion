//go:build linux

package paneuser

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
	found, err := signalSession(parent, os.Getuid())
	fmt.Printf("CONTROL paneuser signalSession (product): %d processes of session %d, error %v\n", found, parent, err)
}
