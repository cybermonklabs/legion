package workflow

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestImplementerBranchOfferAfterMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base      string
		wantPreparation bool
	}{
		{name: "own merge into main", base: "main"},
		{name: "own merge into another issue", base: "legion/LEGION-209"},
		{name: "open pull request", base: "main", wantPreparation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := textEngine()
			root := stepRoot(t, pool, phase.Admitted)
			branch := claim.IssueBranch(root.Key)
			pr := record.PullRequest{Issue: root.Key, Repo: root.Repo, Number: 42, Branch: branch,
				Base: tc.base, HeadSHA: "head", State: record.PullRequestOpen, Failing: []string{}}
			if !tc.wantPreparation {
				pr.State, pr.MergedAsOwn, pr.MergedAt, pr.MergeSHA = record.PullRequestMerged, true, stepClock, "merge"
			}
			seedPR(t, pool, pr)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			brief := lastStart(t, pool, root.Key, claim.RoleImplementer)
			command := "\"$(which legion)\" working-copy --branch " + branch
			offered := strings.Contains(brief, command+" --from ") || strings.Contains(brief, command+" --base ")
			if offered != tc.wantPreparation {
				t.Fatalf("branch preparation offered = %t, want %t for pull request %s into %s: %q",
					offered, tc.wantPreparation, pr.State, tc.base, brief)
			}
		})
	}
}
