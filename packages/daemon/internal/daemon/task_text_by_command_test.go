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

func TestTodaysTaskTextsKeepEveryByte(t *testing.T) {
	t.Parallel()
	const golden = "testdata/todays-task-texts.txt"
	var got strings.Builder
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "acceptance", "merger", "retro", "critic"} {
		c := taskTextOf(role)
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&got, "=== %s\n%s\n", role, text)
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

func TestARetroHearsFromItsTaskHowToReport(t *testing.T) {
	t.Parallel()
	const none = "Send no `verdict`, `report` or `failed_tasks`."
	for _, tc := range []struct {
		name      string
		attests   []string
		byCommand bool
		want      []string
		never     []string
	}{
		{name: "with the tool", want: []string{"`handoff_complete`", "`plan_rating`", "`plan_reason`", "`task_report`", "Task report identity: {", none},
			never: []string{"dispatch report"}},
		{name: "with the tool, where it also checks a task", attests: []string{"build"}, want: []string{"`handoff_complete`", "`plan_rating`", "`plan_reason`"},
			never: []string{none, "dispatch report"}},
		{name: "by command", byCommand: true, want: []string{"### Report your result", "dispatch report", `"rating"`, `"rating_reason"`},
			never: []string{"handoff_complete", "plan_rating", "task_report", "Task report identity:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := taskTextOf("retro")
			c.attempt.Inputs, c.attempt.Definition.Attests = nil, tc.attests
			c.snapshot.Attempts[0] = c.attempt
			text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed,
				taskTextOptions{TaskByCommand: tc.byCommand, ServesAs: claim.RoleImplementer})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("the retro's text lacks %q:\n%s", want, text)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(text, never) {
					t.Errorf("the retro's text has %q, which its way to report does not take:\n%s", never, text)
				}
			}
		})
	}
}

func TestTheTextOfATaskByCommandEndsWithTheReportCommand(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, role := range []string{"planner", "implementer", "joiner", "tester", "reviewer", "merger"} {
		c := taskTextOf(role)
		if role == "merger" {
			c.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{Key: c.attempt.TaskKey, Role: role, Serves: new("default/prepare")}}
		}
		today, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
		if err != nil {
			t.Fatal(err)
		}
		work, _, found := strings.Cut(today, "\n\nTask report identity: ")
		if !found {
			t.Fatalf("today's text of the %s names no report identity:\n%s", role, today)
		}
		got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true})
		if err != nil {
			t.Fatal(err)
		}
		task := taskway.Task{Role: role, Revision: head, Repository: "acme/widgets", PullRequest: 17, Judges: []string{"prepare"}, Delivers: role == "merger"}
		rules, ends := strings.CutSuffix(got, "\n\n"+task.ReportSection())
		rules, starts := strings.CutPrefix(rules, work)
		if !starts || !ends || (rules != "") != (role == "merger") {
			t.Errorf("the %s's text of a task by command is:\n%s\nwant today's text with the report command in place of the identity, and only for a merger its rules before it:\n%s", role, got, work)
		}
	}
	for _, role := range []string{"architect", "acceptance", "retro", "critic"} {
		c := taskTextOf(role)
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true})
		if text != "" || err == nil || !strings.Contains(err.Error(), role) || !strings.Contains(err.Error(), "not ready") {
			t.Errorf("the %s's text of a task by command = %q, %v; want a refusal that names the role and says its text is not ready", role, text, err)
		}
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
			for _, byCommand := range []bool{false, true} {
				if byCommand && tc.role == "repo-checker" {
					continue
				}
				render := func(merges bool) string {
					t.Helper()
					c.snapshot.Plan.Tasks[0].Merges = &merges
					brief, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: byCommand})
					if err != nil {
						t.Fatal(err)
					}
					return brief
				}
				without, with := render(false), render(true)
				if !tc.want {
					if with != without {
						t.Fatalf("selecting merge duty changed the %s brief (by command %t):\n%s\nwant:\n%s", tc.role, byCommand, with, without)
					}
					continue
				}
				field := "`pull_request`"
				if byCommand {
					field = `"pull_request":`
					if !strings.Contains(with, "This task is bound to the commit in the form, and Dispatch takes no other.") {
						t.Fatalf("the report no longer states which commit Dispatch takes:\n%s", with)
					}
				}
				if strings.Contains(without, field) || !strings.Contains(with, field) ||
					!strings.Contains(with, "your own task delivers") || !strings.Contains(with, "whose work you checked") {
					t.Fatalf("the optional result pull was not shown only for the selected merge (by command %t):\n%s\nwithout merge duty:\n%s",
						byCommand, with, without)
				}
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
		text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true})
		if err != nil {
			t.Fatal(err)
		}
		if want := "List the tasks that failed by these IDs: `prepare`, `backoff`."; !strings.Contains(text, want) {
			t.Errorf("the %s's text of a check of two tasks is:\n%s\nwant in it: %s", role, text, want)
		}
	}
}

// A check of a merge in production has the role of a tester, and its report decides the task alone.
func TestTheTextOfACheckInProductionByCommandAsksForTheVerdictOnItsMerge(t *testing.T) {
	t.Parallel()
	c := taskTextOf("tester")
	c.attempt.TaskKey = "generated/production/LEGION-209%2Fplan-md%23work@1/1"
	c.attempt.Definition.ID, c.attempt.Definition.BlockID, c.attempt.Definition.Type = c.attempt.TaskKey, c.attempt.TaskKey, "production"
	got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true})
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

// A typed task gives a merger the rules for the queue, the merge bot and a stack beside its brief. An
// agent that reads its task by command gets no typed task, so its text holds them.
func TestTheTextOfAMergerByCommandHoldsTheRulesForItsMerge(t *testing.T) {
	t.Parallel()
	c := taskTextOf("merger")
	got, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"expectedHeadOid", "RemovedFromMergeQueueEvent", "`merge-bot`", "`unstack`", "--match-head-commit",
		"`Dispatch: LEGION-209`", "`dispatch steps --issue LEGION-209`", "ask the reviewer for a fresh review"} {
		if !strings.Contains(got, want) {
			t.Errorf("the merger's text by command does not name %s:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"handoff", "merged_pull_request", "HANDOFF_ALREADY_RECORDED", "eclare a wait", "task_report"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("the merger's text by command names %q, which it has no tool for:\n%s", unwanted, got)
		}
	}
	comment, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{TaskByCommand: true, CommentReviews: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(comment, "ask the reviewer for a fresh review") {
		t.Errorf("where reviews are comments, the merger's text asks for a fresh review:\n%s", comment)
	}
}
