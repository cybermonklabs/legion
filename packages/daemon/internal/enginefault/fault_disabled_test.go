//go:build !enginefault

package enginefault

import "testing"

func TestProductionIgnoresRigFaults(t *testing.T) {
	checkFaultProcess(t, "after-intent", "after-intent", "", 0, "hook returned")
	checkFaultProcess(t, "controls", "skip-snapshot-after-gap", "", 0, "snapshot=false receipt=false")
	checkFaultProcess(t, "controls", "skip-receipt-epoch", "", 0, "snapshot=false receipt=false")
	checkFaultProcess(t, "answer", "", "architect_authority", 0, "other=false first=false retry=false")
}
