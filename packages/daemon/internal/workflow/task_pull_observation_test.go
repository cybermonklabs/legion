package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// TestATaskFormPullRequestObservationLeavesItsStepsToDispatch applies a new head and a merge of a
// task-form issue's pull request. The daemon writes its mirror of the pull request and leaves the
// steps to Dispatch: pullRequestSynchronized (pullrequest.go:361-367) and merged (:738-744) mark
// the issue as the fact's task pull observation and return before raising a pull request event,
// and SettleFact (run_end.go:104-105) does not settle that issue. So the apply changes no table
// of the core or of the steps. Dispatch takes the new head from its pull_request_heads row and
// decides the stale passes there (api/gate_task_ordinary_head.go).
//
// Each control applies the same fact as an ordinary issue's (no task synchronize, no TaskIssue):
// the daemon then raises the event into its core, and the same table read sees a core table
// change, so the read can see a step change.
//
// Red controls (approval-commit dir): rc-d1-synchronize-raises-the-event removes the synchronize's
// early return (the synchronize row fails); rc-d2-settle-takes-the-observed-issue settles the
// observed issue (both task rows fail); rc-d3-merge-raises-the-event removes the merge's early
// return (the merge row fails).
func TestATaskFormPullRequestObservationLeavesItsStepsToDispatch(t *testing.T) {
	t.Parallel()
	steps := []string{"core_effects", "core_events", "core_live_obligations", "core_subjects", "phases", "step_sign_offs", "step_starts"}
	at := lateApplied.Add(time.Second)
	merge := func(taskIssue string) intake.Fact {
		return intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: headThree, HeadSHA: headTwo, Base: "main",
			MergedAt: at, TaskIssue: taskIssue}
	}
	for _, tc := range []struct {
		name     string
		taskForm bool
		fact     intake.Fact
		state    record.PullRequestState
	}{
		{name: "control_ordinary_synchronize", fact: recoverySync(headOne, headTwo, at), state: record.PullRequestOpen},
		{name: "task_form_synchronize", taskForm: true, fact: recoverySync(headOne, headTwo, at), state: record.PullRequestOpen},
		{name: "control_ordinary_merge", fact: merge(""), state: record.PullRequestMerged},
		{name: "task_form_merge", taskForm: true, fact: merge("LEGION-208"), state: record.PullRequestMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := reviewRoot()
			root.Repo, root.GitHubRepo = "acme/widgets", "acme/widgets"
			seedAt(t, pool, root, phase.Reviewing)
			seedPR(t, pool, record.PullRequest{Repo: root.Repo, Number: 42, Branch: "legion/LEGION-208",
				Issue: root.Key, State: record.PullRequestOpen, HeadSHA: headOne, HeadUpdatedAt: lateApplied})
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.ReadMergeState = func(PullRequestKey) {}
			if tc.taskForm {
				engine.UseTaskSynchronize()
			}
			before := testdb.TableRows(t, pool)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", t.Name(), tc.fact, engine, admissionStub{}); err != nil {
				t.Fatalf("apply %T: %v", tc.fact, err)
			}
			changed := testdb.ChangedTables(before, testdb.TableRows(t, pool))
			var stepped []string
			for _, table := range changed {
				if slices.Contains(steps, table) {
					stepped = append(stepped, table)
				}
			}
			if tc.taskForm && len(stepped) != 0 {
				t.Fatalf("the task-form %T changed %v (all changes %v); want no table of the core or of the steps", tc.fact, stepped, changed)
			}
			if !tc.taskForm && len(stepped) == 0 {
				t.Fatalf("the control: the ordinary %T changed %v and no table of the core or of the steps; the read cannot see a step change", tc.fact, changed)
			}
			var head, state string
			if err := pool.QueryRow(t.Context(), `select head_sha, state from pull_requests where repo = 'acme/widgets' and number = 42`).
				Scan(&head, &state); err != nil {
				t.Fatal(err)
			}
			if head != headTwo || record.PullRequestState(state) != tc.state || !slices.Contains(changed, "pull_requests") {
				t.Fatalf("the mirror of acme/widgets#42 is at %s in state %s (changed %v); want %s in state %s", head, state, changed, headTwo, tc.state)
			}
		})
	}
}
