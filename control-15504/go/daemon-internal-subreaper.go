//go:build linux

package subreaper

import (
	"fmt"
	"os"
	"testing"
)

func TestControl15504(t *testing.T) {
	if os.Getenv("CTL_PARENT") == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	reaped, err := NewGuard().pass()
	fmt.Printf("CONTROL subreaper Guard.pass (product): reaped %d, error %v\n", len(reaped), err)
}
