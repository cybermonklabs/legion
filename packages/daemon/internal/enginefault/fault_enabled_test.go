//go:build enginefault

package enginefault

import "testing"

func TestCrashAtSelectedPoint(t *testing.T) {
	for _, point := range []string{"after-intent", "after-receipt"} {
		t.Run(point, func(t *testing.T) {
			checkFaultProcess(t, point, point, 86, point)
			checkFaultProcess(t, point, "", 0, "hook returned")
		})
	}
}

func TestControlPointsAreIndependent(t *testing.T) {
	checkFaultProcess(t, "controls", "skip-receipt-epoch", 0, "receipt=true")
	checkFaultProcess(t, "controls", "", 0, "receipt=false")
}
