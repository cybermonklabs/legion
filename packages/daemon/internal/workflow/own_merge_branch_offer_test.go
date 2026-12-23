package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestImplementerBranchOfferAfterMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base string
		stacked    bool
	}{
		{name: "own merge", base: "main"},
		{name: "stacked merge", base: "legion/LEGION-209", stacked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := textEngine()
			root := stepRoot(t, pool, phase.Admitted)
			branch := claim.IssueBranch(root.Key)
			seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 42,
				Branch: branch, Base: tc.base, HeadSHA: "head", MergeSHA: "merge", MergedAt: stepClock,
				State: record.PullRequestMerged, MergedAsOwn: !tc.stacked, MergedIntoIssueBase: tc.stacked,
				Failing: []string{}})
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			brief := lastStart(t, pool, root.Key, claim.RoleImplementer)
			command := "legion working-copy --branch " + branch + " --from "
			if offered := strings.Contains(brief, command); offered != tc.stacked {
				if offered {
					t.Fatalf("the retry brief offers to recreate deleted ref refs/heads/%s: %q", branch, brief)
				}
				t.Fatalf("the brief for a merge into another issue omits %q: %q", command, brief)
			}
		})
	}
}
