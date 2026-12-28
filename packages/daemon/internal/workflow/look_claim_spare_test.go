package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheMergesCloseSparesTheClaimTheLookRunsOn(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	second, err := claim.AgentToken("legion", "LEGION-209", claim.Agent(string(claim.RoleTester)+"-2"))
	if err != nil {
		t.Fatalf("the second tester's token of LEGION-209: %v", err)
	}
	seedRunAt(t, rig.pool, "LEGION-209", 7, placeOf(record.PlaceStep, todaysPlaces()[claim.RoleTester]), second,
		record.RunEntry{Entry: 2, Task: "Test the change."}, time.Now().UTC(), false)
	rig.apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	rig.closeChild()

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
	for _, op := range []string{"issue_close", "end_session"} {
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
