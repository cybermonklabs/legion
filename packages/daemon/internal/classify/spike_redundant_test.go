package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Spike INFRA-6532 (B), finding 1: a settlement redelivered after a settlement of the same head
// that is newer by its attempt set but lower by its generation. With no head run open the
// redelivery is applied (equal attempt set, higher generation, ClassifySettlement says newer);
// with a run open redundantSettlement drops it as "a redelivery that replays as nothing". So
// whether the push came before or after its head changes the CI judgement (Generation and
// Snapshot), against #2379's promise and the doc of redundantSettlement. This test pins the
// behaviour as it is today: it fails once the fold no longer depends on the push's place.
func TestSpikeRedeliveryAfterLowerGenerationDependsOnPushOrder(t *testing.T) {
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
	t.Logf("push first: run=%v gen=%d snap=%q; head first: run=%v gen=%d snap=%q",
		pushFirst.Run != nil, pushFirst.Generation, pushFirst.Snapshot, headFirst.Run != nil, headFirst.Generation, headFirst.Snapshot)
	if headFirst.Run != nil || !JudgementChanged(pushFirst, headFirst) || pushFirst.Generation != 5 || headFirst.Generation != 3 {
		t.Errorf("the push-order dependence this test pins is gone")
	}
}

// Spike INFRA-6532 (B), finding 2: a reopen that names no head, where a recorded push names no
// head either, moves the head to "" when no run is open and replays as nothing inside one
// (Classify.Counterexample.reopen_push_first_head and reopen_push_last_head in the Lean model).
func TestSpikeEmptyHeadReopenDependsOnPushOrder(t *testing.T) {
	p := record.ClassifiedPush{Before: "h1", SHA: "h2", Sender: "u"}
	q := record.ClassifiedPush{Before: "h2", SHA: "", Sender: "u"}
	first := AdvancePullRequestHead(ApplyPush(record.PullRequest{HeadSHA: "h1"}, p), Arrival{}, "h2")
	last := first
	first = Reopen(ApplyPush(first, q), "")
	last = ApplyPush(Reopen(last, ""), q)
	if first.HeadSHA != "" || last.HeadSHA != "h2" {
		t.Errorf("pinned dependence gone: push first head %q, push last head %q", first.HeadSHA, last.HeadSHA)
	}
}
