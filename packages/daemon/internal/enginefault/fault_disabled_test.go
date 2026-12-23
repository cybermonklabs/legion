//go:build !enginefault

package enginefault

import "testing"

func TestProductionIgnoresRigFaults(t *testing.T) {
	checkFaultProcess(t, "after-intent", "after-intent", "", 0, "hook returned")
	checkFaultProcess(t, "controls", "skip-release-drain", "", 0, "release=false role=false")
	checkFaultProcess(t, "controls", "refuse-lost-role-at-apply", "", 0, "release=false role=false")
	checkFaultProcess(t, "answer", "", "architect_authority", 0, "other=false first=false retry=false")
}
