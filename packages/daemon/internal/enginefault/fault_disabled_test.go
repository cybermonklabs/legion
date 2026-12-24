//go:build !enginefault

package enginefault

import "testing"

func TestProductionIgnoresRigFaults(t *testing.T) {
	checkFaultProcess(t, "after-intent", "after-intent", 0, "hook returned")
	checkFaultProcess(t, "controls", "skip-receipt-epoch", 0, "receipt=false")
}
