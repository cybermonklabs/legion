package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestAReplayAnswerBelowTheReplayReconciledEntryLeavesOutItsReconciledRecords: a caller that states
// a contract below the replay-reconciled entry parses each record's outcome with the four words
// before it, so it is served the answer without the reconciled record; a caller at the entry is
// served every record. The count of open give-ups left does not change.
func TestAReplayAnswerBelowTheReplayReconciledEntryLeavesOutItsReconciledRecords(t *testing.T) {
	t.Parallel()
	entry := entryNumber(replayReconciledContract)
	answer := IntakeReplayResponse{Replayed: []ReplayedGiveUpView{
		{ID: 41, Consumer: "legion-go-LEGION-dispatch", StreamSeq: 6044801, Outcome: intake.ReplayApplied},
		{ID: 42, Consumer: "legion-go-LEGION-dispatch", StreamSeq: 6044802, Outcome: intake.ReplayReconciled},
		{ID: 43, Consumer: "legion-go-LEGION-dispatch", StreamSeq: 6044803, Outcome: intake.ReplayFailed, Error: "unsupported durable subject"},
	}, Remaining: 1}
	for _, tc := range []struct {
		contract int
		want     []int64
	}{
		{contract: entry - 1, want: []int64{41, 43}},
		{contract: entry, want: []int64{41, 42, 43}},
	} {
		shaped, _ := shapeAnswer(AnswerIntakeReplay, answer, tc.contract, tc.contract)
		served, ok := shaped.(IntakeReplayResponse)
		if !ok {
			t.Fatalf("the replay answer at %d was served as %T", tc.contract, shaped)
		}
		var ids []int64
		for _, replayed := range served.Replayed {
			ids = append(ids, replayed.ID)
		}
		if !slices.Equal(ids, tc.want) || served.Remaining != 1 {
			t.Errorf("the replay answer at %d (entry %d) serves records %v with %d left, want %v with 1 left", tc.contract, entry, ids, served.Remaining, tc.want)
		}
	}
	if len(answer.Replayed) != 3 {
		t.Errorf("shaping changed the answer it was given: %d records left, want 3", len(answer.Replayed))
	}
}
