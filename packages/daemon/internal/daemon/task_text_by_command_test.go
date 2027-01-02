package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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
			Attempts: []dispatch.WorkflowAttempt{attempt, {ID: "input", Task: "prepare", TaskKey: "default/prepare",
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

func TestTheTextOfATaskHoldsItsWorkAndEndsWithTheReportCommand(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "merger"} {
		c := taskTextOf(role)
		if role == "merger" {
			c.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{Key: c.attempt.TaskKey, Role: role, Serves: new("default/prepare")}}
		}
		got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		task := taskway.Task{Role: role, Revision: head, Repository: "acme/widgets", PullRequest: 17, Judges: []string{"prepare"}, Delivers: role == "merger"}
		work, ends := strings.CutSuffix(got, "\n\n"+task.ReportSection())
		if !ends {
			t.Errorf("the %s's text does not end with its report command:\n%s", role, got)
		}
		at := 0
		for _, part := range []string{
			"Work on task LEGION-209/plan-md#work@1 of LEGION-209 as " + role + ".", "Use acme/widgets at revision " + head + ".", "Assigned pull request: acme/widgets#17.",
			"### Role prompt\n\nPreserve caller-visible outcomes.", "### Task instructions\n\nRepair the retry loop.", "### Skills\n\nskill://test-driven-development",
			"### Docs\n\ndocs/retry.md", "Input default/prepare at " + head + ": Prepared the exact input.", "### Failure round findings",
			"CI check retry-ci failed in acme/widgets at revision " + head + " on job retry-matrix (linux).", "https://github.com/acme/widgets/actions/runs/304/job/519",
		} {
			next := strings.Index(work[at:], part)
			if next < 0 {
				t.Fatalf("the %s's text holds no %q in its place:\n%s", role, part, work)
			}
			at += next
		}
	}
	for _, role := range []string{"acceptance", "retro", "critic"} {
		c := taskTextOf(role)
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if text != "" || err == nil || !strings.Contains(err.Error(), `the role "`+role+`" serves as no role of Legion`) {
			t.Errorf("the %s's text = %q, %v; want a refusal that names the role", role, text, err)
		}
	}
}

func TestTheArchitectGetsTheTextOfAnAcceptance(t *testing.T) {
	t.Parallel()
	c := taskTextOf("acceptance")
	text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{Runs: claim.RoleArchitect})
	if err != nil || !strings.Contains(text, "dispatch report --body") || !strings.Contains(text, `"verdict"`) {
		t.Errorf("the architect's text of an acceptance = %q, %v; want its report command with a verdict", text, err)
	}
}

func TestTaskLaunchBriefUsesOnlyTheSelectedMergeDutyOfAnImplementationAttester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, roleType    string
		attests, transfer, want bool
	}{
		{name: "implementation attester", role: "implementer", attests: true, want: true},
		{name: "transferred joining attester", role: "joiner", attests: true, transfer: true, want: true},
		{name: "repository implementation", role: "repo-checker", roleType: "implementation", attests: true, want: true},
		{name: "implementation without attests", role: "implementer"},
		{name: "reviewer", role: "reviewer", attests: true},
		{name: "tester", role: "tester", roleType: "testing", attests: true},
		{name: "merger", role: "merger", attests: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := taskTextOf(tc.role)
			if tc.attests {
				c.attempt.Definition.Attests = []string{"prepare"}
			}
			c.attempt.Definition.Type = tc.roleType
			c.attempt.Definition.Merges = new(true)
			selected := c.attempt.Definition
			if tc.transfer {
				selected.ID, selected.BlockID = "joined", "LEGION-209/plan-md#joined@2"
				c.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: selected.ID, Key: c.attempt.TaskKey, Role: tc.role}}
			}
			c.snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{selected}}
			options := taskTextOptions{}
			if tc.role == "repo-checker" {
				options.ServesAs = claim.RoleImplementer
			}
			render := func(merges bool) string {
				t.Helper()
				c.snapshot.Plan.Tasks[0].Merges = &merges
				brief, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, options)
				if err != nil {
					t.Fatal(err)
				}
				return brief
			}
			without, with := render(false), render(true)
			if !tc.want {
				if with != without {
					t.Fatalf("selecting merge duty changed the %s brief:\n%s\nwant:\n%s", tc.role, with, without)
				}
				return
			}
			if !strings.Contains(with, "This task is bound to the commit in the form, and Dispatch takes no other.") {
				t.Fatalf("the report no longer states which commit Dispatch takes:\n%s", with)
			}
			const field = `"pull_request":`
			if strings.Contains(without, field) || !strings.Contains(with, field) ||
				!strings.Contains(with, "your own task delivers") || !strings.Contains(with, "whose work you checked") {
				t.Fatalf("the optional result pull was not shown only for the selected merge:\n%s\nwithout merge duty:\n%s", with, without)
			}
		})
	}
}

// Dispatch takes the IDs of the tasks that failed, and refuses their keys. An input that the task
// does not attest is not a task that it can fail.
func TestTheTextOfACheckOfSeveralTasksListsTheirIDs(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "merger"} {
		c := taskTextOf(role)
		for _, input := range []struct {
			task    string
			attests bool
		}{{"backoff", true}, {"notes", false}} {
			c.snapshot.Attempts = append(c.snapshot.Attempts, dispatch.WorkflowAttempt{
				ID: "input-" + input.task, Task: input.task, TaskKey: "LEGION-209/plan-md#" + input.task + "@1",
				Report: &report.Receipt{ID: input.task + "-report", Run: "input-" + input.task, Launch: 1, Facts: report.Facts{
					Summary: "Finished " + input.task + ".", Commit: strings.Repeat("c", 40), Body: "{}"}}})
			c.attempt.Inputs = append(c.attempt.Inputs, dispatch.WorkflowInput{Attempt: "input-" + input.task, Attests: input.attests})
		}
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if want := "List the tasks that failed by these IDs: `prepare`, `backoff`."; !strings.Contains(text, want) {
			t.Errorf("the %s's text of a check of two tasks is:\n%s\nwant in it: %s", role, text, want)
		}
	}
}

// A check of a merge in production has the role of a tester, and its report decides the task alone.
func TestTheTextOfACheckInProductionAsksForTheVerdictOnItsMerge(t *testing.T) {
	t.Parallel()
	c := taskTextOf("tester")
	c.attempt.TaskKey = "generated/production/LEGION-209%2Fplan-md%23work@1/1"
	c.attempt.Definition.ID, c.attempt.Definition.BlockID, c.attempt.Definition.Type = c.attempt.TaskKey, c.attempt.TaskKey, "production"
	got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(got, "### Report your result")
	for _, want := range []string{"production", `"verdict"`, `"commit": "0123456789abcdef0123456789abcdef01234567"`} {
		if !strings.Contains(section, want) {
			t.Errorf("the end of the text does not name %s:\n%s", want, section)
		}
	}
	if strings.Contains(section, "implementerProof") {
		t.Errorf("the end of the text asks a check in production to judge the implementer's results:\n%s", section)
	}
}

func TestTheTextOfAMergerHoldsTheRulesForItsMerge(t *testing.T) {
	t.Parallel()
	c := taskTextOf("merger")
	got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"expectedHeadOid", "RemovedFromMergeQueueEvent", "`merge-bot`", "`unstack`", "--match-head-commit",
		"`Dispatch: LEGION-209`", "`dispatch steps --issue LEGION-209`", "ask the reviewer for a fresh review"} {
		if !strings.Contains(got, want) {
			t.Errorf("the merger's text does not name %s:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"handoff", "merged_pull_request", "HANDOFF_ALREADY_RECORDED", "eclare a wait", "task_report"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("the merger's text names %q, which it has no tool for:\n%s", unwanted, got)
		}
	}
	comment, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{CommentReviews: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(comment, "ask the reviewer for a fresh review") {
		t.Errorf("where reviews are comments, the merger's text asks for a fresh review:\n%s", comment)
	}
}
