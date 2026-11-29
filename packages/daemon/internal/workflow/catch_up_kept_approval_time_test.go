package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Main's catch-up of a kept decision (workflow/catch_up.go via workflow/parked_decision.go at
// d46ec4e0 and c03d3afe) named it with no time: "While nobody in %s's tree could hear it, a person
// decided on the tree: %s (%s by %s)". The branch adds a time, and round 13 keeps the time a person
// approved a spec document on the kept row's words (the daemon's noticeWords: "An approval and a
// carried gate's opening carry no words but the act's time"). Its kept-decisions task names that
// time in `at` (KeptDecisionsOf). The catch-up's `at` (keptFacts) is when the daemon kept the
// decision, so the person's time must reach the architect in `answer_at`. INFRA-3686's R2: "The
// fields are those of the kind, the issue, the act, the actor, the time, ...".
func TestACatchUpNamesWhenThePersonMadeAKeptApproval(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	approved := time.Date(2026, 11, 21, 21, 12, 53, 0, time.UTC)
	kept := time.Date(2026, 11, 22, 3, 12, 0, 0, time.UTC)
	decision := record.ParkedDecision{Ref: stepRef(root, record.DesignStepSpec), Issue: root, Decision: record.DecisionDesignApproved,
		Actor: "user:alice", At: kept, Words: &record.ActWords{By: "user:alice", At: approved}}
	owed := record.KeptDecisions{Decisions: []record.DecisionMark{decision.Mark()}}

	task := KeptDecisionsOf(root, owed)
	if len(task.Kept) != 1 || !task.Kept[0].At.Equal(approved) {
		t.Fatalf("the kept-decisions task names %+v; want the approval at %s, when the person approved", task.Kept, approved)
	}
	facts, _ := keptFacts(owed)
	if len(facts.Decisions) != 1 {
		t.Fatalf("the catch-up names the kept decisions %+v; want the one approval", facts.Decisions)
	}
	named := facts.Decisions[0]
	if !named.At.Equal(approved) && !named.AnswerAt.Equal(approved) {
		t.Errorf("the catch-up names the kept approval at %s and answer_at %s; want the person's time %s in one of them, as the kept-decisions "+
			"task of the same approval names it in `at`", named.At.Format(time.RFC3339), named.AnswerAt.Format(time.RFC3339), approved.Format(time.RFC3339))
	}
}
