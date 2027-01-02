package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTheMergerAndTheRetroOfAPullRequestWorkInOneMergeCopyAtItsHead(t *testing.T) {
	t.Parallel()
	const project, issue, model = "s1", "WORK-1", "test-provider/model"
	head := strings.Repeat("b", 40)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{stateDir: t.TempDir(), project: project, runtimeName: "kubernetes", prompts: composer, models: []string{model}}
	spawn := func(role claim.Role, definition dispatch.WorkflowTask, placement report.Placement) *runtime.TaskWorktree {
		t.Helper()
		worker, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withTaskLaunch(t.Context(), taskLaunchSpec{Definition: definition, Placement: placement})
		spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: worker, Issue: issue, Tree: issue, Role: role})
		if err != nil {
			t.Fatalf("the %s's spawn spec: %v", role, err)
		}
		return spec.TaskWorktree
	}
	merged := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source", Revision: head, PullRequest: 1}
	mergerTask := "generated/merger/1/" + issue + "/plan-md#i@1"
	retroTask := claim.RetroTaskPrefix + "1/" + issue + "/plan-md#i@1"
	merger := spawn(claim.RoleMerger, dispatch.WorkflowTask{Role: "merger", ID: mergerTask, BlockID: mergerTask, Model: model}, merged)
	retro := spawn(claim.RoleRetro, dispatch.WorkflowTask{Role: "retro", ID: retroTask, BlockID: retroTask, Model: model}, merged)
	if merger == nil || retro == nil {
		t.Fatalf("the merger's copy is %+v and the retro's %+v, want both to work in a copy of the pull request's head, not in the issue's working copy", merger, retro)
	}
	if merger.Revision != head || retro.Revision != head || merger.Name == retro.Name {
		t.Fatalf("the merger's copy is %+v and the retro's %+v, want a copy of each agent's own at %s", *merger, *retro, head)
	}

	other := merged
	other.PullRequest, other.Revision = 2, strings.Repeat("c", 40)
	if next := spawn(claim.RoleMerger, dispatch.WorkflowTask{Role: "merger", ID: mergerTask, BlockID: mergerTask, Model: model}, other); next == nil || next.Name != merger.Name || next.Revision != other.Revision {
		t.Fatalf("the merger of another pull request got copy %+v, want its own copy %s at %s", next, merger.Name, other.Revision)
	}

	implementer := spawn(claim.RoleImplementer, dispatch.WorkflowTask{Role: "implementer", Type: "implementation", Model: model},
		report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source"})
	if implementer != nil {
		t.Fatalf("an implementer placed in the issue's working copy got copy %+v, want none", *implementer)
	}
}

func TestOnlyAMergerOrRetroOfARecordedPullRequestHeadInTheIssueCopyUsesTheMergeCopy(t *testing.T) {
	t.Parallel()
	const issue = "WORK-1"
	const worker claim.Token = "legion-s1-work-1-place-2"
	head := strings.Repeat("d", 40)
	merged := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "Acme/Source", Revision: head, PullRequest: 7}
	with := func(change func(*report.Placement)) report.Placement {
		p := merged
		change(&p)
		return p
	}
	issueCopy, recorded := "", "legion/WORK-1.kept"
	for _, tc := range []struct {
		name    string
		task    taskLaunchSpec
		uses    bool
		sandbox string
	}{
		{name: "merger", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: merged, Worker: worker}, uses: true},
		{name: "retro", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "retro"}, Placement: merged, Worker: worker}, uses: true},
		{name: "default workspace", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Workspace = "" }), Worker: worker}, uses: true},
		{name: "no worker", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: merged}},
		{name: "reviewer", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "reviewer"}, Placement: merged, Worker: worker}},
		{name: "implementer", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "implementer"}, Placement: merged, Worker: worker}},
		{name: "outside", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: merged, Worker: worker, Outside: true}},
		{name: "own worktree", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Workspace = "worktree" }), Worker: worker}},
		{name: "pod", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Workspace = "pod" }), Worker: worker}},
		{name: "no pull request", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "retro"}, Placement: with(func(p *report.Placement) { p.PullRequest = 0 }), Worker: worker}},
		{name: "no revision", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Revision = "" }), Worker: worker}},
		{name: "zero revision", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Revision = strings.Repeat("0", 40) }), Worker: worker}},
		{name: "no repository", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: with(func(p *report.Placement) { p.Repository = "" }), Worker: worker}},
		{name: "attempt first ran in the issue copy", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "merger"}, Placement: merged, Worker: worker, SandboxWorktree: &issueCopy}, uses: true, sandbox: "issue"},
		{name: "attempt first ran in a recorded copy", task: taskLaunchSpec{Definition: dispatch.WorkflowTask{Role: "retro"}, Placement: merged, Worker: worker, SandboxWorktree: &recorded}, uses: true, sandbox: recorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.task.usesMergeCopy(); got != tc.uses {
				t.Fatalf("usesMergeCopy() = %t, want %t", got, tc.uses)
			}
			live := tc.task.sharedPlaceWorktree(issue)
			switch {
			case tc.sandbox == "issue" || !tc.uses && tc.task.Placement.Workspace != "worktree":
				if live != "" || tc.task.usesTaskWorktree() {
					t.Fatalf("the process stands in copy %q, want the issue's working copy", live)
				}
			case tc.sandbox != "":
				if live != tc.sandbox {
					t.Fatalf("the process stands in copy %q, want the recorded %q", live, tc.sandbox)
				}
			case tc.uses:
				want := workspace.NativeTaskWorktree(issue, "merge-copy:"+string(worker))
				if live != want || tc.task.taskWorktree(issue) != (runtime.TaskWorktree{Name: want, Revision: head}) {
					t.Fatalf("the process stands in copy %q with worktree %+v, want %q at %s", live, tc.task.taskWorktree(issue), want, head)
				}
			}
		})
	}
}

func TestALiveMergerInItsCopyKeepsItsProcessForItsNextTask(t *testing.T) {
	t.Parallel()
	const issue = "WORK-1"
	const worker claim.Token = "legion-s1-work-1-merger"
	head, next := strings.Repeat("e", 40), strings.Repeat("f", 40)
	task := "generated/merger/2/" + issue + "/plan-md#i@1"
	copyName := workspace.NativeTaskWorktree(issue, "merge-copy:"+string(worker))
	start := func(definition dispatch.WorkflowTask, pull int, revision string) *taskStart {
		return &taskStart{
			issue:    issue,
			snapshot: dispatch.WorkflowSnapshot{Issue: issue},
			attempt:  dispatch.WorkflowAttempt{TaskKey: definition.ID, Definition: definition},
			c:        supervise.Claim{Token: worker, Issue: issue, Role: claim.RoleMerger},
			expected: report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source"},
			binding:  report.Binding{Repository: "acme/source", PullRequest: pull, Revision: revision},
		}
	}
	merger := dispatch.WorkflowTask{Role: "merger", ID: task, BlockID: task}
	for _, tc := range []struct {
		name  string
		start *taskStart
		live  string
		want  bool
	}{
		{name: "same pull request, new head, not bound yet", start: start(merger, 1, next), live: copyName, want: true},
		{name: "same pull request, same head", start: start(merger, 1, head), live: copyName, want: true},
		{name: "another pull request", start: start(merger, 2, next), live: copyName, want: true},
		{name: "a process from before the copy, in the issue's working copy", start: start(merger, 1, next), live: "", want: true},
		{name: "a process in a copy of another agent", start: start(merger, 1, next), live: workspace.NativeTaskWorktree(issue, "merge-copy:legion-s1-work-1-retro"), want: false},
		{name: "an implementer in a copy", start: start(dispatch.WorkflowTask{Role: "implementer", ID: "WORK-1/plan-md#i@1", BlockID: "WORK-1/plan-md#i@1"}, 1, next), live: copyName, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.start.issuePlaceMatches(tc.live); got != tc.want {
				t.Fatalf("a live process in %q matches the next task: %t, want %t", tc.live, got, tc.want)
			}
		})
	}
}

func TestTheBriefOfAMergeCopyTaskOpensTheCopyAtItsRevision(t *testing.T) {
	t.Parallel()
	const issue = "WORK-1"
	head := strings.Repeat("a", 40)
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source", Revision: head, PullRequest: 3}
	brief := func(role string) string {
		t.Helper()
		key := "generated/" + role + "/1/" + issue + "/plan-md#i@1"
		attempt := dispatch.WorkflowAttempt{ID: "attempt-1", TaskKey: key, Definition: dispatch.WorkflowTask{Role: role, ID: key, BlockID: key}}
		launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: key, Attempt: "attempt-1", Launch: 1}, Claim: "legion-s1-work-1-" + claim.Token(role)}
		text, err := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}, attempt, launch,
			report.Confirmation{Placement: &placement}, taskTextOptions{})
		if err != nil {
			t.Fatalf("the %s's brief: %v", role, err)
		}
		return text
	}
	command := "`jj -R \"$LEGION_WORKSPACE\" new " + head + "`"
	for _, role := range []string{"merger", "retro"} {
		if text := brief(role); !strings.Contains(text, command) {
			t.Errorf("the %s's brief lacks %s:\n%s", role, command, text)
		}
	}
	if text := brief("reviewer"); strings.Contains(text, "LEGION_WORKSPACE") {
		t.Errorf("the reviewer's brief names a copy to open:\n%s", text)
	}
}
