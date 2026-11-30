package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Spike INFRA-6532 (B), finding 1, fixed by INFRA-6661: a settlement delivered again after a
// settlement of the same head that is newer by its attempt set but lower by its generation. With
// no head run open the redelivery is applied (equal attempt set, higher generation,
// ClassifySettlement says newer); with a run open it was dropped as a copy, so whether the push
// came before or after its head changed the CI judgement. A copy is now dropped only when it
// changes nothing (redundantSettlement), so both orders end at generation 5
// (Classify.PushOrderRegressions.push_first_generation and push_last_generation).
func TestSpikeRedeliveryAfterLowerGenerationStandsInEveryOrder(t *testing.T) {
	c := SettlementCandidate{Head: "h2", CheckRuns: []record.AttemptRun{{Name: "A", ID: 1}}, Generation: 5, Snapshot: "s5"}
	c2 := SettlementCandidate{Head: "h2", CheckRuns: []record.AttemptRun{{Name: "A", ID: 1}, {Name: "B", ID: 1}}, Generation: 3, Snapshot: "s3"}
	push := record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: "u"}
	start := record.PullRequest{HeadSHA: "h1"}

	pushFirst := ApplyPush(start, push)
	pushFirst = AdvancePullRequestHead(pushFirst, Arrival{}, "h2")
	headFirst := AdvancePullRequestHead(start, Arrival{}, "h2")
	if pushFirst.Run != nil || headFirst.Run == nil {
		t.Fatalf("setup: pushFirst run %v headFirst run %v", pushFirst.Run != nil, headFirst.Run != nil)
	}
	for _, cand := range []SettlementCandidate{c, c2, c} {
		pushFirst, _ = ApplyCheckSettlement(pushFirst, cand)
		headFirst, _ = ApplyCheckSettlement(headFirst, cand)
	}
	headFirst = ApplyPush(headFirst, push)
	if headFirst.Run != nil || JudgementChanged(pushFirst, headFirst) || pushFirst.Generation != 5 || headFirst.Generation != 5 {
		t.Errorf("push first: run=%v gen=%d snap=%q; head first: run=%v gen=%d snap=%q, want generation 5 in both and no run open",
			pushFirst.Run != nil, pushFirst.Generation, pushFirst.Snapshot, headFirst.Run != nil, headFirst.Generation, headFirst.Snapshot)
	}
}

// Spike INFRA-6532 (B), finding 2, fixed by INFRA-6661: a reopen that names no head, where a
// recorded push names no head either, moved the head to "" when no run was open and replayed as
// nothing inside one. A reopen that names no head now moves none (MovesBy), so the head stays h2
// in both orders (Classify.PushOrderRegressions.reopen_push_first_head and reopen_push_last_head).
func TestSpikeEmptyHeadReopenMovesNoHead(t *testing.T) {
	p := record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: "u"}
	q := record.ClassifiedPush{Before: "h2", SHA: "", Sender: "u"}
	first := AdvancePullRequestHead(ApplyPush(record.PullRequest{HeadSHA: "h1"}, p), Arrival{}, "h2")
	last := first
	first = Reopen(ApplyPush(first, q), "")
	last = ApplyPush(Reopen(last, ""), q)
	if first.HeadSHA != "h2" || last.HeadSHA != "h2" || JudgementChanged(first, last) {
		t.Errorf("push first head %q, push last head %q, want h2 in both", first.HeadSHA, last.HeadSHA)
	}
}
