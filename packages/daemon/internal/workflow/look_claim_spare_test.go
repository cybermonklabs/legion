package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestTheMergesCloseSparesTheClaimTheLookRunsOn pins that the issue's close at its merge, which
// opens the production check, spares the claim the check's looks run on. The checking role's step
// was worked by a second agent of the role (`tester-2`, its own claim, as a numbered name gives it),
// so the role's phases row names that claim, and the look's start runs on it (lookStart). The close
// at the merge (leave's spare of the checking role's step worker) must queue no stop of that claim:
// a close that spared the role's own token instead would stop the claim the first look was just
// started on.
func TestTheMergesCloseSparesTheClaimTheLookRunsOn(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	second, err := claim.AgentToken("legion", "LEGION-209", claim.Agent(string(claim.RoleTester)+"-2"))
	if err != nil {
		t.Fatalf("the second tester's token of LEGION-209: %v", err)
	}
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: second,
		StepTask: "test", StepPlace: 2, Entry: 2, EntryTask: "Test the change."})
	rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	// A merged child waits in verifying; a person's close opens its check, as childCheckRig does.
	rig.apply("child-closed", intake.DispatchIssue{Key: "LEGION-209", Seq: 2, Type: "issue.closed", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"})

	started := false
	for _, start := range superviseRowsOf(t, rig.pool, "LEGION-209", "start") {
		token, err := start.ClaimOf("legion", "LEGION-209")
		if err != nil {
			t.Fatalf("the claim of a start row: %v", err)
		}
		started = started || (start.CheckLook == 1 && token == second)
	}
	if !started {
		t.Fatalf("look 1 did not start on %s: the case's premise", second)
	}
	for _, op := range []string{"issue_close", "suspend"} {
		for _, row := range superviseRowsOf(t, rig.pool, "LEGION-209", op) {
			token, err := row.ClaimOf("legion", "LEGION-209")
			if err != nil {
				t.Fatalf("the claim of a %s row: %v", op, err)
			}
			if token == second {
				t.Fatalf("the merge's close queued a %s of %s, the claim the look runs on: the close must spare the claim that works the checking role's step", op, second)
			}
		}
	}
}
