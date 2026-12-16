package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A settlement is GitHub's answer read back at a later moment: its generation is when the read
// started, its snapshot a digest of what GitHub answered. A second read of an unchanged answer,
// the same check runs and the same snapshot at a higher generation, is the same observation
// delivered again, so it moves nothing; a changed answer at that generation is newer. Control:
// order equal attempt sets by generation alone (ClassifySettlement), and the unchanged answer is
// newer.
func TestASecondReadOfAnUnchangedAnswerIsADuplicateWhateverItsGeneration(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "build", ID: 900}}
	pr := record.PullRequest{CheckedHead: "h1", CheckRuns: runs, Generation: 1_700_000_000_000_000, Snapshot: "digest-a"}
	unchanged := SettlementCandidate{Head: "h1", CheckRuns: runs, Generation: 1_700_000_000_500_000, Snapshot: "digest-a"}
	if got := ClassifySettlement(pr, unchanged); got != SettlementDuplicate {
		t.Errorf("a later read of the same answer is %s, want %s", got, SettlementDuplicate)
	}
	changed := unchanged
	changed.Snapshot = "digest-b"
	if got := ClassifySettlement(pr, changed); got != SettlementNewer {
		t.Errorf("a later read of a changed answer is %s, want %s", got, SettlementNewer)
	}
}

// Reads of one commit can commit out of the order they started in: an operator's replay of a
// give-up reads beside the consumer. Answer A stands from the read at generation 1; a read that
// started at 2 saw answer B and is slow; a read started at 3 sees A again and commits first, as a
// duplicate that changes nothing; then B commits. B is stale, since a read that started after it
// saw A, with no head run open and with one. Control: leave the kept generation where the duplicate
// found it (settle, ApplyCheckSettlement), and B applies over the answer read after it.
func TestAnEarlierReadCommittingAfterALaterUnchangedOneIsStale(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "build", ID: 900}}
	read := func(generation int64, snapshot string, failing ...string) SettlementCandidate {
		return SettlementCandidate{Head: "h1", CheckRuns: runs, Generation: generation, Snapshot: snapshot, Failing: append([]string{}, failing...)}
	}
	for _, tc := range []struct {
		name string
		pr   record.PullRequest
	}{
		{name: "no head run open", pr: record.PullRequest{HeadSHA: "h1", Failing: []string{}}},
		{name: "a head run open", pr: AdvancePullRequestHead(record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{}}, Arrival{}, "h1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr, applied := ApplyCheckSettlement(tc.pr, read(1, "digest-a"))
			if !applied || pr.Snapshot != "digest-a" {
				t.Fatalf("answer A applied %v with snapshot %q, want it applied", applied, pr.Snapshot)
			}
			steps := runSteps(pr)
			pr, applied = ApplyCheckSettlement(pr, read(3, "digest-a"))
			if applied || runSteps(pr) != steps || pr.Generation != 3 {
				t.Fatalf("the later read of A applied %v, %d steps (want %d), generation %d; want nothing applied, no step taken and generation 3 kept",
					applied, runSteps(pr), steps, pr.Generation)
			}
			pr, applied = ApplyCheckSettlement(pr, read(2, "digest-b", "build"))
			if pr.Snapshot != "digest-a" || len(pr.Failing) != 0 {
				t.Fatalf("the earlier read of B committing last applied %v and left snapshot %q failing %v; want A standing", applied, pr.Snapshot, pr.Failing)
			}
		})
	}
}
