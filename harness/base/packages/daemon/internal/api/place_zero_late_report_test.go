package api

import (
	"testing"
)

func handoffRecordsWritten(t *testing.T, h *harness) int {
	t.Helper()
	if h.handoffs == nil {
		t.Fatal("the harness keeps no Dispatch handoff records")
	}
	return len(h.handoffs.written)
}
