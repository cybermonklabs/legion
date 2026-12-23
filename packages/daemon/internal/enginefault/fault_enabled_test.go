//go:build enginefault

package enginefault

import "testing"

func TestCrashAtSelectedPoint(t *testing.T) {
	for _, point := range []string{"after-intent", "after-grant-commit", "after-receipt", "after-request-commit"} {
		t.Run(point, func(t *testing.T) {
			checkFaultProcess(t, point, point, "", 86, point)
			checkFaultProcess(t, point, "", "", 0, "hook returned")
			checkFaultProcess(t, point, "skip-release-drain", "", 0, "hook returned")
		})
	}
}

func TestControlPointsAreIndependent(t *testing.T) {
	checkFaultProcess(t, "controls", "skip-release-drain", "", 0, "release=true role=false")
	checkFaultProcess(t, "controls", "refuse-lost-role-at-apply", "", 0, "release=false role=true")
	checkFaultProcess(t, "controls", "", "", 0, "release=false role=false")
}

func TestHoldFirstAnswerOfSelectedKind(t *testing.T) {
	checkFaultProcess(t, "answer", "", "architect_authority", 0, "other=false first=true retry=false")
	checkFaultProcess(t, "answer", "", "", 0, "other=false first=false retry=false")
}
