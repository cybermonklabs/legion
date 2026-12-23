//go:build enginefault

package enginefault

import "testing"

func TestCrashAtSelectedPoint(t *testing.T) {
	for _, point := range []string{"after-intent", "after-receipt", "after-request-commit"} {
		t.Run(point, func(t *testing.T) {
			checkFaultProcess(t, point, point, "", 86, point)
			checkFaultProcess(t, point, "", "", 0, "hook returned")
			checkFaultProcess(t, point, "skip-snapshot-after-gap", "", 0, "hook returned")
		})
	}
}

func TestControlPointsAreIndependent(t *testing.T) {
	checkFaultProcess(t, "controls", "skip-snapshot-after-gap", "", 0, "snapshot=true receipt=false")
	checkFaultProcess(t, "controls", "skip-receipt-epoch", "", 0, "snapshot=false receipt=true")
	checkFaultProcess(t, "controls", "", "", 0, "snapshot=false receipt=false")
}

func TestHoldFirstAnswerOfSelectedKind(t *testing.T) {
	checkFaultProcess(t, "answer", "", "architect_authority", 0, "other=false first=true retry=false")
	checkFaultProcess(t, "answer", "", "", 0, "other=false first=false retry=false")
}
