package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAPlanWaitingAtGenerationZeroKeepsEarlierTaskWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		later, adopting bool
	}{
		{name: "first version before re-entry"},
		{name: "later version before re-entry", later: true},
		{name: "first version before adoption", adopting: true},
		{name: "later version before adoption", later: true, adopting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
			seedTasks(t, pool, child.Key, child.Generation,
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"b"}, state: record.TaskWaiting})
			branch := claim.IssueBranch(child.Key)
			seedTaskBranch(t, pool, child.Key, "b", branch)
			seedRun(t, pool, child.Key, child.Generation, "b", 1, claim.Token(treeRoleToken(t, child.Key, claim.RoleImplementer)), false)
			seedPR(t, pool, record.PullRequest{Issue: child.Key, Repo: child.Repo, Number: 43, Branch: branch, Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen})
			execSQL(t, pool, `update issues set issue_state = 'done', phase = 'done', status = 'backlog' where key = $1`, child.Key)
			var adopting string
			if tc.adopting {
				const parked = "LEGION-210"
				seedIssue(t, pool, record.Issue{Key: parked, Tree: parked, Project: root.Project,
					Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
					Generation: 1, OwnState: record.IssueDone, Phase: phase.Done, Status: "backlog"})
				execSQL(t, pool, `update issues set tree = $2 where key = $1`, child.Key, parked)
				// The releasing owner gave the fallback plan and now replaces it before the release.
				adopting = root.Key
				execSQL(t, pool, `update issue_plans set given_by = $2 where issue = $1`,
					child.Key, string(treeRoleToken(t, root.Key, claim.RoleArchitect)))
			}

			apply := applyFacts(t, pool, engine)
			if tc.later {
				keep := ownersPlan(t, child.Key, 0, 1, keyed(t, "b", "", []string{"implementer:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "b"))
				keep.Adopting = adopting
				mustTake(t, "the plan that keeps b", apply("keep-pending-b", keep))
			}
			remove := ownersPlan(t, child.Key, 0, 2, keyed(t, "z", "", []string{"implementer:z"}))
			remove.Adopting = adopting
			result := apply("remove-pending-b", remove)
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || len(result.Refusal.Reasons) != 1 ||
				result.Refusal.Reasons[0].Task != "b" || !strings.Contains(result.Refusal.Reasons[0].Reason, "pull request #43") {
				t.Fatalf("remove b from the parked child's plan: got %+v, want PLAN_REFUSED naming b and pull request #43", result.Refusal)
			}
		})
	}
}
