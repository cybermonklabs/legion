package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The workflow's answer to whether a claim still works its issue's current run, which decides
// whether its background work holds another claim's adoption of the issue's working copy
// (workflowRuntime.worksCurrentRun, supervisor.claimBackgroundWork), is read from the claim's own
// run at the issue's run (openStepRun). A worker works the run while it works an open step of it,
// and not once the issue has moved past that step, whether to its next phase or to a new run. The
// architect works its issue in every phase, and a claim on an issue the daemon does not record is
// not the workflow's, so both answer yes.
func TestWorksCurrentRunAnswersFromTheClaimsOpenStep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-211"
	seed := func(at phase.Phase, run uint64) {
		t.Helper()
		putOutboxIssue(t, pool, records, record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION",
			Title: "works its run", Phase: at, Generation: run, Status: "in_progress", Rank: "00000",
		})
	}
	works := (&workflowRuntime{pool: pool, records: records}).worksCurrentRun
	ask := func(issue string, role claim.Role, want bool, when string) {
		t.Helper()
		got, err := works(context.Background(), supervise.Claim{Token: mustClaimToken(t, issue, role), Project: "legion",
			Issue: issue, Role: role})
		if err != nil {
			t.Fatalf("worksCurrentRun(%s's %s) %s: %v", issue, role, when, err)
		}
		if got != want {
			t.Fatalf("worksCurrentRun(%s's %s) %s = %v, want %v", issue, role, when, got, want)
		}
	}

	seed(phase.Implementing, 2)
	seedEntryRun(t, pool, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
	ask(key, claim.RoleImplementer, true, "while it implements")
	ask(key, claim.RoleTester, false, "before any step of it runs")
	ask(key, claim.RoleArchitect, true, "in implementing")
	ask("LEGION-999", claim.RoleImplementer, true, "on an issue the workflow never recorded")

	seed(phase.Testing, 2)
	ask(key, claim.RoleImplementer, false, "once the issue reached testing")
	ask(key, claim.RoleTester, true, "while it tests")

	seed(phase.Planning, 3)
	ask(key, claim.RoleImplementer, false, "once the issue moved to its next run")
	ask(key, claim.RoleTester, false, "once the issue moved to its next run")
	ask(key, claim.RolePlanner, true, "while it plans the next run")
	ask(key, claim.RoleArchitect, true, "in the next run")
}
