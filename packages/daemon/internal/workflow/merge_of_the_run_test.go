package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestARunWithNoPlanRowsTakesItsLinkedOwnPullRequestAsItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{"its own pull request alone", false},
		{"beside an open pull request of an earlier run on a branch no task holds", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, pool, pending := storeBeforeTheStepRuns(t)
			const key = "LEGION-208"
			legacyRoot(t, pool, key, phase.Merging, nil, "in_progress")
			legacyPullRequest := func(number int, branch, head, base string) {
				execSQL(t, pool, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled,
					fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red, review_seen, state, checked_head,
					required_workflows, required_workflows_head, mergeability, merge_state, base)
					values ($1, 'sjawhar/legion', $2, $3, $4, now(), '[]', '[]', 0, 0, '[]', 1, '', '', false, 0, 'open', '', '[]', '', 'MERGEABLE',
					'clean', $5)`, key, number, branch, head, base)
			}
			legacyPullRequest(42, claim.IssueBranch(key), "head", "")
			if tc.earlier {
				legacyPullRequest(41, "legion/LEGION-208.a", "head-41", "main")
			}
			if got := textRows(t, pool, `select concat_ws(' ', (select count(*) from issue_plans where issue = $1),
				(select count(*) from plan_tasks where issue = $1))`, key); !slices.Equal(got, []string{"0 0"}) {
				t.Fatalf("premise: before the upgrade %s holds plans and plan tasks %q, want none: the release before left it with no plan rows", key, got)
			}
			if applied, err := st.Migrate(t.Context()); err != nil || applied != pending {
				t.Fatalf("the deploy's migrate over the release before = %d migrations, %v; want the %d from the step runs on", applied, err, pending)
			}
			root := storedIssue(t, pool, key)
			apply := applyFacts(t, pool, noCheckEngine())
			mustSpend(t, "the link of #42", apply("linked-42", linkEvent(t, pool, root.Key, "", 2, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 42})))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || !pr.Linked || pr.Branch != claim.IssueBranch(root.Key) {
				t.Fatalf("premise: #42 is %+v, want it linked, on %s", pr, claim.IssueBranch(root.Key))
			}
			mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			closedDone(t, pool, root.Key, "the merge of #42, the run's own pull request, linked")
		})
	}
}
