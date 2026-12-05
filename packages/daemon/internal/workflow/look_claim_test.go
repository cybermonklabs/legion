package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestALooksRetirementReachesTheClaimItsStartReached pins that a look of a production check ends on
// the claim it was started on. The checking role's step was worked by a second agent of the role
// (`tester-2`, its own claim, as a numbered name gives it), so the role's phases row names that
// claim. The look's start (lookStart) names no claim, so the executor starts the role's own token
// (record.SuperviseRequest.ClaimOf); a look that ends unreported (here at its bound) queues a
// retire_look row, and that row must reach the claim the start reached. A retirement that names
// another claim leaves the look's task on the claim that runs it.
func TestALooksRetirementReachesTheClaimItsStartReached(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	second := walkSecondAgent(t, "LEGION-209", claim.RoleTester)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: second,
		StepTask: "test", StepPlace: 2, Entry: 2, EntryTask: "Test the change."})
	rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	// A merged child waits in verifying; a person's close opens its check, as childCheckRig does.
	rig.apply("child-closed", intake.DispatchIssue{Key: "LEGION-209", Seq: 2, Type: "issue.closed", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"})

	var started []claim.Token
	for _, start := range superviseRowsOf(t, rig.pool, "LEGION-209", "start") {
		if start.CheckLook != 1 {
			continue
		}
		token, err := start.ClaimOf("legion", "LEGION-209")
		if err != nil {
			t.Fatalf("the claim of look 1's start: %v", err)
		}
		started = append(started, token)
	}
	if len(started) != 1 {
		t.Fatalf("look 1's starts reach %v, want one start: the case's premise", started)
	}

	rig.clock.now = checkOpened.Add(CheckLookBound)
	if res := rig.apply("look-bound", intake.CheckLookEnded{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Cause: "look bound"}); res.Refusal != nil {
		t.Fatalf("look bound refused: %+v", res.Refusal)
	}
	retires := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look")
	if len(retires) != 1 {
		t.Fatalf("the look's end queued %d retire_look rows, want one", len(retires))
	}
	retired, err := retires[0].ClaimOf("legion", "LEGION-209")
	if err != nil {
		t.Fatalf("the claim of the retire_look row: %v", err)
	}
	if retired != started[0] {
		t.Fatalf("look 1 started on %s and its retirement reaches %s: the retirement must end the look's task on the claim that runs it", started[0], retired)
	}
}
