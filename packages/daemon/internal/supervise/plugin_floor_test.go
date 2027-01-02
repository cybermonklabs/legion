package supervise

import (
	"testing"
)

const (
	floorContract = 30
	olderContract = floorContract - 1
	markedTask    = "work that needs the newer plugin"
)

func floorHarness(t *testing.T) *harness {
	t.Helper()
	h := updateHarness(t, olderContract)
	h.reach(StateReady)
	return h
}
