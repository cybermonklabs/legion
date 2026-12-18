package workspace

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
	found := gitProcessesUnder(t, dir+"/bin")
	seen := map[string]bool{}
	for _, line := range found {
		seen[line] = true
	}
	fmt.Printf("CONTROL workspace gitProcessesUnder (processgroup_test): %d listed, %d distinct\n", len(found), len(seen))
}
