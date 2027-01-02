package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTheMergerAndTheRetroOfAPullRequestWorkInCopiesOfTheirOwnAtItsHead(t *testing.T) {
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
			worktree := tc.task.taskWorktree(issue)
			switch {
			case tc.sandbox == "issue" || !tc.uses && tc.task.Placement.Workspace != "worktree":
				if tc.task.usesTaskWorktree() {
					t.Fatalf("the task opens copy %+v, want the issue's working copy", worktree)
				}
			case tc.sandbox != "":
				if !tc.task.usesTaskWorktree() || worktree.Name != tc.sandbox {
					t.Fatalf("the task opens copy %+v, want the recorded %q", worktree, tc.sandbox)
				}
			case tc.uses:
				want := runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(issue, "merge-copy:"+string(worker)), Revision: head}
				if !tc.task.usesTaskWorktree() || worktree != want {
					t.Fatalf("the task opens copy %+v, want %+v", worktree, want)
				}
			}
		})
	}
}

func TestALiveMergerInItsCopyKeepsItsProcessForItsNextTask(t *testing.T) {
	t.Parallel()
	const issue = "WORK-1"
	merger, retro := claim.Token("legion-s1-work-1-merger"), claim.Token("legion-s1-work-1-retro")
	unbound := report.Placement{Workspace: "issue", PlaceKey: issue}
	bound := func(pull int, revision string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source", PullRequest: pull, Revision: strings.Repeat(revision, 40)}
	}
	start := func(worker claim.Token, role string, placement report.Placement) *taskStart {
		task := "generated/" + role + "/2/" + issue + "/plan-md#i@1"
		definition := dispatch.WorkflowTask{Role: role, ID: task, BlockID: task}
		return &taskStart{
			issue:    issue,
			snapshot: dispatch.WorkflowSnapshot{Issue: issue},
			attempt:  dispatch.WorkflowAttempt{TaskKey: task, Definition: definition},
			c:        supervise.Claim{Token: worker, Issue: issue, Role: claim.Role(role)},
			expected: placement,
		}
	}
	copyOf := func(worker claim.Token) string {
		return workspace.NativeTaskWorktree(issue, "merge-copy:"+string(worker))
	}
	for _, tc := range []struct {
		name  string
		start *taskStart
		live  string
		want  taskgraph.StartAction
	}{
		{name: "the next task of the same pull request, not bound yet", start: start(merger, "merger", unbound), live: copyOf(merger), want: taskgraph.AttachProcess},
		{name: "the next task of the same pull request at a new head", start: start(merger, "merger", bound(1, "e")), live: copyOf(merger), want: taskgraph.AttachProcess},
		{name: "the next task of another pull request", start: start(merger, "merger", bound(2, "f")), live: copyOf(merger), want: taskgraph.AttachProcess},
		{name: "a retro's next task with no pull request", start: start(retro, "retro", unbound), live: copyOf(retro), want: taskgraph.AttachProcess},
		{name: "a process from before the copy, in the issue's working copy", start: start(merger, "merger", bound(1, "e")), live: "", want: taskgraph.AttachProcess},
		{name: "a process in the copy of another agent", start: start(merger, "merger", bound(1, "e")), live: copyOf(retro), want: taskgraph.ReplaceSession},
		{name: "an implementer in a copy", start: start("legion-s1-work-1-implementer", "implementer", bound(1, "e")), live: copyOf("legion-s1-work-1-implementer"), want: taskgraph.ReplaceSession},
		{name: "a merger placed in a pod", start: start(merger, "merger", report.Placement{Workspace: "pod", PlaceKey: issue}), live: copyOf(merger), want: taskgraph.ReplaceSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
			facts := taskgraph.StartFacts{Place: taskgraph.PlaceDiffers, Fit: taskgraph.SessionFit{Read: true}, Confirmed: true,
=======
			facts := taskgraph.StartFacts{Left: taskgraph.StartLeft{Settled: true}, Place: taskgraph.PlaceDiffers,
				Fit: taskgraph.SessionFit{Read: true}, Confirmed: true,
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62
				Worker: taskgraph.StartWorker{State: taskgraph.WorkerFree, Process: taskgraph.ProcessRuns, Session: "kept"}}
			if tc.start.issuePlaceMatches(tc.live) {
				facts.Place = taskgraph.PlaceMatches
			}
			if got := taskgraph.NextStart(facts); got.Do != tc.want {
				t.Fatalf("a live process in copy %q at its next task: %+v, want %v", tc.live, got, tc.want)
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
