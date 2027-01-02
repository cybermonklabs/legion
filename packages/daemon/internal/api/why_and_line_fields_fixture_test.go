package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var waitingOnIssueKind = record.LineWaitingOnIssue.String()

func waitingOnIssueMember() Issue {
	holds := false
	since := time.Date(2026, 11, 10, 15, 11, 32, 0, time.UTC)
	return Issue{Key: "LEGION-213", Phase: phase.Implementing, Status: "in_progress",
		WaitingLine: &WaitingLineView{Place: 3, Length: 3, Part: "returned", Kind: waitingOnIssueKind,
			PartPlace: 2, PartLength: 2, HoldsSlot: &holds, Since: &since,
			Reason: "It gave its admission slot back to wait on LEGION-7 at 2026-11-10T15:11:32Z."}}
}

func jsonFields(t *testing.T, what string, object []byte) map[string]string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		t.Fatalf("decode %s, %s: %v", what, object, err)
	}
	written := make(map[string]string, len(fields))
	for name, value := range fields {
		written[name] = string(value)
	}
	return written
}

func fieldNames(fields map[string]string) []string {
	return slices.Sorted(maps.Keys(fields))
}
