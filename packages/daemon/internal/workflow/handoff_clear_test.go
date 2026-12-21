package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// handoffCompletionOf names each of row's handoff commit, handoff record and completion time that
// row holds.
func handoffCompletionOf(row record.PhaseRow) []string {
	var held []string
	if row.HandoffCommit != "" {
		held = append(held, "handoff commit "+row.HandoffCommit)
	}
	if row.HandoffRecord != "" {
		held = append(held, "handoff record "+row.HandoffRecord)
	}
	if !row.CompletedAt.IsZero() {
		held = append(held, "completed at "+row.CompletedAt.Format(time.RFC3339))
	}
	return held
}

// The clear of a handoff (phaseHandoff{}.onto), which clearHandoff writes when a role starts a new
// phase and stepRunRow writes for a step's first run, empties a row's handoff commit, its handoff
// record and its completion time together, so the row it leaves holds no completion that lacks a
// time. The same check sees all three on the row before the clear.
func TestAClearedHandoffHoldsNoCompletion(t *testing.T) {
	t.Parallel()
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester", StepTask: "default", StepPlace: 3,
		HandoffCommit: "c3", HandoffRecord: "rec-test", HandoffVersion: 1, HandoffReport: `{"test":1}`, HandoffSession: "ses-tester",
		Verdict: "pass", Summary: "tests pass", CompletedAt: time.Date(2027, 6, 1, 9, 0, 0, 0, time.UTC)}
	if held := handoffCompletionOf(row); len(held) != 3 {
		t.Fatalf("the row before the clear holds %v, want its handoff commit, handoff record and completion time", held)
	}
	if held := handoffCompletionOf(phaseHandoff{}.onto(row)); len(held) != 0 {
		t.Fatalf("the cleared row holds %v, want no handoff commit, no handoff record and the zero completion time", held)
	}
}
