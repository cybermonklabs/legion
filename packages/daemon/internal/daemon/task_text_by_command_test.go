package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type taskTextCase struct {
	snapshot  dispatch.WorkflowSnapshot
	attempt   dispatch.WorkflowAttempt
	launch    store.SavedTaskLaunch
	confirmed report.Confirmation
}

func taskTextOf(role string) taskTextCase {
	const head = "0123456789abcdef0123456789abcdef01234567"
	job, log := "retry-matrix (linux)", "https://github.com/acme/widgets/actions/runs/304/job/519"
	prompt := "Preserve caller-visible outcomes."
	attempt := dispatch.WorkflowAttempt{ID: "attempt-7", TaskKey: "LEGION-209/plan-md#work@1",
		Definition: dispatch.WorkflowTask{ID: "work", BlockID: "LEGION-209/plan-md#work@1", Role: role, RolePrompt: &prompt,
			Text: "Repair the retry loop.", Guidance: dispatch.WorkflowTaskGuidance{Skills: "skill://test-driven-development", Docs: "docs/retry.md"}},
		Inputs: []dispatch.WorkflowInput{{Attempt: "input", Attests: true}}, Findings: []string{"input-report"}}
	return taskTextCase{
		snapshot: dispatch.WorkflowSnapshot{Issue: "LEGION-209",
			Attempts: []dispatch.WorkflowAttempt{attempt, {ID: "input", TaskKey: "default/prepare",
				Report: &report.Receipt{ID: "input-report", Run: "input", Launch: 1, Facts: report.Facts{
					Summary: "Prepared the exact input.", Commit: head, Body: `{"head":"` + head + `"}`}}}},
			CIFailures: []dispatch.WorkflowCIFailure{{Fix: attempt.ID, Repository: "acme/widgets", Head: head, Check: "retry-ci", JobName: &job, LogURL: &log}}},
		attempt: attempt,
		launch: store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-209", Task: attempt.TaskKey, Attempt: attempt.ID, Launch: 3},
			TaskLaunchProof: claim.TaskLaunchProof{TeamRun: "team-1", BindingID: "binding-9"}},
		confirmed: report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, ReviewBase: strings.Repeat("b", 40),
			Placement: &report.Placement{Repository: "acme/widgets", Revision: head, PullRequest: 17, RepositoryID: 100, PullID: 200}},
	}
}

func TestTodaysTaskTextsKeepEveryByte(t *testing.T) {
	t.Parallel()
	const golden = "testdata/todays-task-texts.txt"
	var got strings.Builder
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "acceptance", "merger", "retro", "critic"} {
		c := taskTextOf(role)
		fmt.Fprintf(&got, "=== %s\n%s\n", role, renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, false))
	}
	if *updateStateFixtures {
		if err := os.WriteFile(golden, []byte(got.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("today's task texts changed:\n%s\nwant:\n%s", got.String(), want)
	}
}
