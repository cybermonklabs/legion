package answer

import (
	"fmt"
	"os"
	"testing"
)

func TestControl15504(t *testing.T) {
	if os.Getenv("CTL_DIR") == "" {
		t.Skip("the control run of google/gvisor#15504 sets CTL_DIR")
	}
	// The population runs 50 blockers with `--resume ctl15504` in their argv.
	pids := processesResuming(t, "ctl15504")
	seen := map[int]bool{}
	for _, pid := range pids {
		seen[pid] = true
	}
	fmt.Printf("CONTROL answer processesResuming (contract_test; command_test wants exactly one): %d listed, %d distinct\n", len(pids), len(seen))
}
