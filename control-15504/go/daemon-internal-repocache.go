package repocache

import (
	"fmt"
	"os"
	"testing"
)

func TestControl15504(t *testing.T) {
	if os.Getenv("CTL_PARENT") == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_PARENT")
	}
	reaped, err := reapExited()
	fmt.Printf("CONTROL repocache reapExited (product): reaped %d, error %v\n", reaped, err)
}
