//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTaskCIFailuresShareTheActiveJoinFix(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	fixture := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}
	const repo, number = "acme/widgets", 70
	rig.ServeTaskPullIdentity(repo, number)
	rig.SetPlan(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	team := uuid.NewString()
	source := rig.Take(t, "join", team)
	joining := rig.Worker(t, "session-joiner")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the joiner's pull request", rig.Call(t, http.MethodPut, "/runs/"+source+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": joining.Token, "agent_key": "join-author", "binding_id": binding,
		"repository": repo, "pull_request": number, "revision": apitest.TaskWorkflowHead,
		"readiness_revision": rig.LaunchRevision(t, source),
	}), http.StatusOK)
	apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	joined := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the joined revision", rig.Submit(t, source, binding, joining,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead}), http.StatusOK))
	review := rig.Take(t, "review", team)
	reviewer := rig.Worker(t, "session-reviewer")
	reviewBinding := rig.Confirm(t, review, team, reviewer)
	settler := delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	publish := func(checks ...string) {
		t.Helper()
		head := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{Repo: repo, Head: apitest.TaskWorkflowHead, PullRequests: []int{number}, Checks: checks})
		for _, check := range checks {
			(*delivery.HeadStatesStatesForTest(&head)) = append((*delivery.HeadStatesStatesForTest(&head)), *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: check, State: "no", Reason: "fail", CiCase: "failure", Version: 1}))
		}
		// Publish the issue's owed pull-scope marks with the states, as publishAt does: a
		// publication that leaves a mark owed keeps producer CI intake waiting (c988f7e0).
		scope := fixture.ScopeMarks(t)
		if _, err := delivery.CheckStatesSettlerPublishForTest(settler, t.Context(), rig.Issue.Key, nil, 0, *delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &rig.Issue.Document, PullScopeOwed: scope, Heads: []delivery.HeadStatesForTest{head}})); err != nil {
			t.Fatal(err)
		}
	}
	publish("first")
	fix := rig.TakeReturned(t, "join", "", joined, nil, "first")
	publish("first", "second")
	publish("first", "second")
	read := apitest.DecodeBody[struct {
		CIFailures []workflowstore.TaskCIFailure    `json:"ci_failures"`
		Attempts   []workflowstore.TaskAttempt      `json:"attempts"`
		Rounds     []workflowstore.TaskFailureRound `json:"failure_rounds"`
	}](t, apitest.WantStatus(t, "read the pending joint fix", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(read.CIFailures) != 2 || len(read.Rounds) != 1 || read.CIFailures[0].Source != source || read.CIFailures[1].Source != source ||
		read.CIFailures[0].Fix != fix || read.CIFailures[1].Fix != fix || read.CIFailures[0].Round != read.CIFailures[1].Round {
		t.Fatalf("CI failures did not share one active join fix: %+v", read)
	}
	if len(read.Attempts) != 3 || !slices.Contains(read.Rounds[0].Members, review) || !slices.Contains(read.Rounds[0].Members, fix) {
		t.Fatalf("the round lost the join fix or running review: %+v", read)
	}
	apitest.WantStatus(t, "the owed review can finish during the fix", rig.Submit(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Changes requested", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	if after := fixture.Workflow(t); len(after.FailureRounds) != 1 || len(after.Attempts) != 3 || after.FailureRounds[0].ID != read.Rounds[0].ID {
		t.Fatalf("the review started a second fix or closed the live round: %+v", after)
	}
}

// TestCheckersOfAFailedJobLearnWhichCIFixIsActive fails the required job at the head work reported
// while test and review of work run, and replays the failure. Each running checker gets one notice
// that names the failed check and the CI fix attempt that the daemon took, and says that only
// the fix's agent pushes to work's branch until the fix reports.
func TestCheckersOfAFailedJobLearnWhichCIFixIsActive(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-fix-notice-implementer")
	original := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	checkers := map[string]testserver.TourCaller{}
	for _, check := range []string{"test", "review"} {
		attempt := f.Take(t, check, f.Team)
		checkers[check] = f.Worker(t, "session-fix-notice-"+check)
		f.ConfirmAt(t, attempt, checkers[check], apitest.TaskWorkflowHead)
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", original, nil, "build")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	view := f.Workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || view.CIFailures[0].Fix != fix {
		t.Fatalf("UNKNOWN: the Return did not record one fix %s of %s: %+v", fix, work, view.CIFailures)
	}
	for check, checker := range checkers {
		rows, err := f.Database.Pool.Query(t.Context(), `select body from messages where issue_key = $1 and target = $2 order by created_at, id`,
			f.Issue.Key, "session:"+checker.Token)
		if err != nil {
			t.Fatal(err)
		}
		var bodies []string
		for rows.Next() {
			var body string
			if err := rows.Scan(&body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
		}
		rows.Close()
		if len(bodies) != 1 || !strings.Contains(bodies[0], "on check `build`") || !strings.Contains(bodies[0], "attempt `"+fix+"`") ||
			!strings.Contains(bodies[0], "only its agent pushes to the input's branch until it reports") {
			t.Errorf("the running %s was not told once which CI fix of work is active (attempt %s): %q", check, fix, bodies)
		}
	}
}
