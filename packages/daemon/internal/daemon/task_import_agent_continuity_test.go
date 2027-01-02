package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A V34 process the task import captured keeps its task on its claim through a later project release. The import
// records each captured launch with the claim's token as its agent (legacyTaskWorkflow.launches). A project release
// closes and reopens the task (projectReleaser.stopClaims), so the roster takes it again in an attempt linked to the
// imported one, and it names that attempt's worker from the linked attempt's last launch (taskAgentKey). That worker
// must be the claim that ran the task, not a claim named after its token, and the release's forecast must name the
// same worker (takenTaskWorkerIsArchitect).
func TestATaskTheImportCapturedStaysOnItsClaimAfterALaterProjectRelease(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	for _, tc := range []struct {
		name  string
		role  claim.Role
		agent string
		want  string
	}{
		{name: "root architect of a task its owner runs", role: claim.RoleArchitect, agent: "owner", want: string(claim.RoleArchitect)},
		{name: "implementer", role: claim.RoleImplementer, agent: string(claim.RoleImplementer), want: string(claim.RoleImplementer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			captured := mustClaimToken(t, issue, tc.role)
			task := dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer), Agent: tc.agent}
			imported := dispatch.WorkflowAttempt{ID: "imported", TaskKey: "build", PlanID: "plan", Definition: task,
				Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(captured), Retired: true}}}
			reopened := dispatch.WorkflowAttempt{ID: "reopened", TaskKey: "build", PlanID: "plan", Definition: task,
				Previous: imported.ID, Current: true}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
				Attempts: []dispatch.WorkflowAttempt{imported, reopened}}
			if got := taskAgentKey(snapshot, imported); got != tc.want {
				t.Fatalf("the premise: the imported attempt names agent %q, want %q", got, tc.want)
			}
			if got := taskAgentKey(snapshot, reopened); got != tc.want {
				t.Errorf("after a later project release the roster names agent %q for the task, want %q, the agent of claim %s whose process the import captured",
					got, tc.want, captured)
			}
			architect, why := takenTaskWorkerIsArchitect(snapshot, dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", Attempt: imported.ID})
			if want := tc.want == string(claim.RoleArchitect); architect != want || why != "" {
				t.Errorf("the release forecasts that the attempt the roster takes runs on the architect: %t (%q), want %t, as the roster names agent %q",
					architect, why, want, tc.want)
			}
		})
	}
}

// A task that attests work the import captured from the root architect runs on a worker other than the architect,
// as it does for work the architect reported under the roster (TestTaskReviewReplacesTheArchitectWhoAuthoredItsInputUnderTheOwnerKey).
// The import records the architect's launch with its claim's token as the agent, and both the roster (taskAgentKey)
// and the release's forecast (takenTaskWorkerIsArchitect) must read that launch as the architect's.
func TestATaskThatAttestsWorkTheImportCapturedFromTheArchitectRunsOnAnotherWorker(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	captured := mustClaimToken(t, issue, claim.RoleArchitect)
	build := dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer), Agent: "owner"}
	review := dispatch.WorkflowTask{ID: "review", Role: string(claim.RoleReviewer), Agent: string(claim.RoleArchitect), Attests: []string{build.ID}}
	imported := dispatch.WorkflowAttempt{ID: "imported", TaskKey: "build", PlanID: "plan", Definition: build,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(captured), Retired: true}},
		Report:   &report.Receipt{ID: "imported-report", Issue: issue, Run: "imported", Launch: 1, Status: report.Accepted}}
	reviewing := dispatch.WorkflowAttempt{ID: "reviewing", TaskKey: "review", PlanID: "plan", Definition: review, Current: true,
		Inputs: []dispatch.WorkflowInput{{Attempt: imported.ID, Attests: true}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue,
		Plan:     &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{build, review}},
		Tasks:    []dispatch.WorkflowTaskSlot{{ID: build.ID, Key: "build"}, {ID: review.ID, Key: "review"}},
		Attempts: []dispatch.WorkflowAttempt{imported, reviewing}}
	if got := taskAgentKey(snapshot, reviewing); !strings.HasPrefix(got, "task-") {
		t.Errorf("the task that attests the architect's captured work runs on agent %q, want a fresh task worker, not the author %s", got, captured)
	}
	if architect, why := takenTaskWorkerIsArchitect(snapshot, dispatch.WorkflowTaskSlot{ID: review.ID, Key: "review"}); architect || why == "" {
		t.Errorf("the release forecasts that the task that attests the architect's captured work runs on the architect: %t (%q), want false with the reason",
			architect, why)
	}
}

// A task that attests a result built on work the architect wrote runs on a worker other than the architect: the roster
// counts the work under an attested input's own inputs too (taskAgentWroteCheckedWork). The release's forecast cannot
// know the results Dispatch picks when it opens the task, so it names no worker for it.
func TestATaskThatAttestsWorkBuiltOnTheArchitectsWorkRunsOnAnotherWorker(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	write := dispatch.WorkflowTask{ID: "write", Role: string(claim.RoleImplementer), Agent: "owner"}
	build := dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer),
		Needs: []string{write.ID}}
	review := dispatch.WorkflowTask{ID: "review", Role: string(claim.RoleReviewer), Agent: "owner", Attests: []string{build.ID}}
	written := dispatch.WorkflowAttempt{ID: "written", TaskKey: "write", PlanID: "plan", Definition: write,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(claim.RoleArchitect), Retired: true}},
		Report:   &report.Receipt{ID: "written-report", Issue: issue, Run: "written", Launch: 1, Status: report.Accepted}}
	built := dispatch.WorkflowAttempt{ID: "built", TaskKey: "build", PlanID: "plan", Definition: build,
		Inputs:   []dispatch.WorkflowInput{{Attempt: written.ID}},
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(claim.RoleImplementer), Retired: true}},
		Report:   &report.Receipt{ID: "built-report", Issue: issue, Run: "built", Launch: 1, Status: report.Accepted}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue,
		Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{write, build, review}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: write.ID, Key: "write"}, {ID: build.ID, Key: "build"},
			{ID: review.ID, Key: "review"}},
		Attempts: []dispatch.WorkflowAttempt{written, built}}
	slot := dispatch.WorkflowTaskSlot{ID: review.ID, Key: "review"}
	opened, planned, linked := taskAttemptDispatchOpens(snapshot, slot)
	opened.Inputs = []dispatch.WorkflowInput{{Attempt: built.ID, Attests: true}}
	if got := taskAgentKey(snapshot, opened); !planned || !linked || !strings.HasPrefix(got, "task-") {
		t.Fatalf("the premise: the roster runs the opened task (planned %t, linked %t), which attests work built on the architect's, on agent %q, want a fresh task worker",
			planned, linked, got)
	}
	if architect, why := takenTaskWorkerIsArchitect(snapshot, slot); architect || why == "" {
		t.Errorf("the release forecasts that the task that attests work built on the architect's runs on the architect: %t (%q), want false with the reason",
			architect, why)
	}
}

// A task whose definition gives it the architect's role runs on the architect whatever results Dispatch picks for it to
// attest (taskAgentKey), so the release's forecast says the architect runs it and reports no doubt.
func TestATaskOfTheArchitectsRoleRunsOnTheArchitectWhateverItAttests(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	captured := mustClaimToken(t, issue, claim.RoleArchitect)
	build := dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer), Agent: "owner"}
	accept := dispatch.WorkflowTask{ID: "accept", Role: string(claim.RoleArchitect), Agent: "owner", Attests: []string{build.ID}}
	imported := dispatch.WorkflowAttempt{ID: "imported", TaskKey: "build", PlanID: "plan", Definition: build,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(captured), Retired: true}},
		Report:   &report.Receipt{ID: "imported-report", Issue: issue, Run: "imported", Launch: 1, Status: report.Accepted}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue,
		Plan:     &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{build, accept}},
		Tasks:    []dispatch.WorkflowTaskSlot{{ID: build.ID, Key: "build"}, {ID: accept.ID, Key: "accept"}},
		Attempts: []dispatch.WorkflowAttempt{imported}}
	slot := dispatch.WorkflowTaskSlot{ID: accept.ID, Key: "accept"}
	opened, planned, linked := taskAttemptDispatchOpens(snapshot, slot)
	opened.Inputs = []dispatch.WorkflowInput{{Attempt: imported.ID, Attests: true}}
	if got := taskAgentKey(snapshot, opened); !planned || !linked || got != string(claim.RoleArchitect) {
		t.Fatalf("the premise: the roster runs the opened task (planned %t, linked %t), which attests the architect's work, on agent %q, want the architect",
			planned, linked, got)
	}
	if architect, why := takenTaskWorkerIsArchitect(snapshot, slot); !architect || why != "" {
		t.Errorf("the release forecasts that the task of the architect's role runs on the architect: %t (%q), want true with no doubt", architect, why)
	}
}
