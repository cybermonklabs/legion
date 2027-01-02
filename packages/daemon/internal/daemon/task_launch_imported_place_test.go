package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type importedIssuePlace struct {
	name, key string
	issues    bool
}

func importedIssuePlaces(issue, task string) []importedIssuePlace {
	return []importedIssuePlace{
		{"the issue's key, as Dispatch names it", issue, true},
		{"the issue's branch, as the import names a run on it", claim.IssueBranch(issue), true},
		{"the task's key, as the import names a run with no branch", task, true},
		{"another issue's branch", claim.IssueBranch("LEGION-73"), false},
		{"another task's key", "default/b", false},
	}
}

func resumedImportedWorker(issue string, repository *ghrepo.Repository) supervise.Claim {
	worker := claim.Token("legion-legion-legion-72-task-imported")
	return supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Token: worker, Session: "ses_implementer",
		Generation: 2, Locator: &runtime.Locator{Claim: worker, Incarnation: "pod-1/2"}, WorkingRepository: repository,
		State: supervise.StateReady, SessionRun: supervise.SessionRun{Role: claim.RoleImplementer}}
}

// Dispatch accepts only the exact branch name of the issue for its workspace, and the import names any
// other branch a worktree, so only the exact names are the issue's own workspace.
func TestOnlyTheExactNamesOfTheIssueNameItsOwnWorkspace(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	for _, tc := range []struct {
		name  string
		place report.Placement
		task  string
		want  bool
	}{
		{"the issue's branch", report.Placement{Workspace: "issue", PlaceKey: "legion/LEGION-72"}, "default/a", true},
		{"a worktree on the issue's branch", report.Placement{Workspace: "worktree", PlaceKey: "legion/LEGION-72"}, "default/a", false},
		{"a worktree at the task's key", report.Placement{Workspace: "worktree", PlaceKey: "default/a"}, "default/a", false},
		{"the issue's branch in lower case", report.Placement{Workspace: "issue", PlaceKey: "legion/legion-72"}, "default/a", false},
		{"a longer issue's branch", report.Placement{Workspace: "issue", PlaceKey: "legion/LEGION-720"}, "default/a", false},
		{"a branch under the issue's branch", report.Placement{Workspace: "issue", PlaceKey: "legion/LEGION-72.a"}, "default/a", false},
		{"no key, for a task with no key", report.Placement{Workspace: "issue"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := issueWorkspace(tc.place, issue, tc.task); got != tc.want {
				t.Fatalf("%+v of task %q is %s's own workspace: %t, want %t", tc.place, tc.task, issue, got, tc.want)
			}
		})
	}
}

// The import of the release before's runs (legacyTaskWorkflow.placement) names the issue's own
// workspace by the run's branch, which is the issue's branch, or by the task's key where the run named
// no branch; Dispatch names it by the issue's key. The boot resumed the worker at a new process
// generation, so no launch is held at it, and the imported launch matches the resumed session in each
// of the three names. Another issue's branch and another task's key stay apart.
func TestAnImportedLaunchOnTheIssuesWorkspaceMatchesTheSessionTheBootResumed(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-72", "default/a"
	repository := ghrepo.MustParse("example-org/source")
	resumed := resumedImportedWorker(issue, &repository)
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: task, Attempt: "imported-attempt", Launch: 1},
		Claim: resumed.Token, Session: resumed.Session, TeamRun: "team", ProcessGeneration: 1, BindingID: "imported-binding"}
	for _, place := range importedIssuePlaces(issue, task) {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			attempt := dispatch.WorkflowAttempt{ID: launch.Attempt, TaskKey: task, TeamRun: launch.TeamRun,
				Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: resumed.Session, Agent: string(resumed.Token),
					Placement: &report.Placement{Workspace: "issue", PlaceKey: place.key, Repository: repository.String()}}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
			if matches := taskSessionPlacementMatches(snapshot, issue, resumed, []store.SavedTaskLaunch{launch}, launch, attempt, repository.String()); matches != place.issues {
				t.Fatalf("the launch the import placed at %+v matches the session the boot resumed in %s's own workspace: %t, want %t. "+
					"Where a launch in that workspace does not match, runSelectedTask sets replaceSession %q, leaves the binding's session "+
					"empty and returns, so the resumed worker never gets its step",
					*attempt.Launches[0].Placement, issue, matches, place.issues, "the live session is not in this task's bound workspace")
			}
		})
	}
}

// The resumed worker holds an imported launch at its process's generation, and that launch's attempt
// is no longer current (Dispatch made the next attempt, or receipted its report). The worker's next
// launch is in the same workspace when both places name the issue's own workspace, each by a name of
// its own task, as between two launches that Dispatch placed
// (TestNativeSessionReuseChecksPlacementAndOutsideCustodyIndependently). A place of another kind, of
// another repository, or that names another task's key is another workspace.
func TestTheNextLaunchMatchesTheWorkspaceOfTheHeldImportedLaunch(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	repository := ghrepo.MustParse("example-org/source")
	resumed := resumedImportedWorker(issue, &repository)
	issuePlace := func(key string) report.Placement {
		return report.Placement{Workspace: "issue", PlaceKey: key, Repository: repository.String()}
	}
	matches := func(heldTask string, held report.Placement, nextTask string, next *report.Placement) bool {
		saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: heldTask, Attempt: "imported-attempt", Launch: 1},
			Claim: resumed.Token, Session: resumed.Session, TeamRun: "team", BindingID: "imported-binding",
			ProcessGeneration: resumed.Generation, ProcessLocator: resumed.Locator}
		imported := dispatch.WorkflowAttempt{ID: saved.Attempt, TaskKey: heldTask, TeamRun: "team",
			Launches: []dispatch.WorkflowLaunch{{Number: saved.Launch, Session: resumed.Session, Agent: string(resumed.Token), Placement: &held}}}
		attempt := dispatch.WorkflowAttempt{ID: "next-attempt", TaskKey: nextTask, TeamRun: "team"}
		if nextTask == heldTask {
			attempt.Previous = imported.ID
		}
		if next != nil {
			attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: string(resumed.Token), Placement: next}}
		}
		launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: nextTask, Attempt: attempt.ID, Launch: 1},
			Claim: resumed.Token, TeamRun: "team"}
		snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{imported, attempt}}
		return taskSessionPlacementMatches(snapshot, issue, resumed, []store.SavedTaskLaunch{saved}, launch, attempt, repository.String())
	}
	const task = "default/a"
	for _, place := range importedIssuePlaces(issue, task) {
		t.Run("the task's next attempt after a launch at "+place.name, func(t *testing.T) {
			t.Parallel()
			if got := matches(task, issuePlace(place.key), task, nil); got != place.issues {
				t.Fatalf("the worker that held the launch placed at %q matches the next launch, which the daemon places at the issue's key %q: %t, want %t. "+
					"Where it does not, runSelectedTask replaces the session (%q)", place.key, issue, got, place.issues,
					"the live session is not in this task's bound workspace")
			}
		})
	}
	for _, tc := range []struct {
		name       string
		held, next report.Placement
		want       bool
	}{
		{"two tasks, each at its own task's key", issuePlace("default/a"), issuePlace("default/b"), true},
		{"two tasks, each at the other's key", issuePlace("default/b"), issuePlace("default/a"), false},
		{"a held worktree with the issue's key", report.Placement{Workspace: "worktree", PlaceKey: issue, Repository: repository.String()},
			issuePlace(issue), false},
		{"a held place in another repository", report.Placement{Workspace: "issue", PlaceKey: "default/a", Repository: "example-org/other"},
			issuePlace("default/b"), false},
		{"a held place at the issue's branch and the next in a worktree", issuePlace(claim.IssueBranch(issue)),
			report.Placement{Workspace: "worktree", PlaceKey: issue + "/default/b", Repository: repository.String()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := matches("default/a", tc.held, "default/b", &tc.next); got != tc.want {
				t.Fatalf("the worker that held task default/a's launch at %+v matches task default/b's launch at %+v: %t, want %t",
					tc.held, tc.next, got, tc.want)
			}
		})
	}
}

// An imported implementation keeps the branch the release before gave it for verification.
// A native implementation uses the stable branch of its task.
func TestAnImportedIssueLaunchKeepsItsVerificationBranch(t *testing.T) {
	t.Parallel()
	const issue, repository, issueBranch = "LEGION-72", "example-org/source", "legion/LEGION-72"
	var source legacyTaskWorkflow
	source.Issue.GitHubRepo = repository
	task := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(false)},
		Generation: 1, LegacyTask: "a", Place: 1, Kind: "step"}
	runOn := func(branch string) store.LegacyTaskRun {
		return store.LegacyTaskRun{Generation: 1, Task: "a", Kind: "step", Place: 1, Branch: branch}
	}
	for _, tc := range []struct {
		name  string
		place *report.Placement
		want  string
	}{
		{name: "the import's place of a run with no branch", place: source.placement(issue, task, runOn("")), want: issueBranch},
		{name: "the import's place of a run on the issue's branch", place: source.placement(issue, task, runOn(issueBranch)), want: issueBranch},
		{name: "the native place of the issue", place: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository}, want: "legion/LEGION-72.a"},
		{name: "a run in its own worktree", place: source.placement(issue, task, runOn("legion/LEGION-72.b")), want: "legion/LEGION-72.b"},
		{name: "a run assigned a pull request", place: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository, PullRequest: 17}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "default/a"
			snapshot := dispatch.WorkflowSnapshot{Issue: issue,
				Plan:  &dispatch.WorkflowPlan{Generation: 1, Tasks: []dispatch.WorkflowTask{task.WorkflowTask}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Role: task.Role, Key: key, Attempt: "imported-attempt"}},
				Attempts: []dispatch.WorkflowAttempt{{ID: "imported-attempt", Task: task.ID, TaskKey: key, Definition: task.WorkflowTask,
					Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: tc.place}}}},
			}
			got := nonmergingIssueBranches(snapshot, nil)
			if tc.want != "" && (len(got) != 1 || got[0].branch != tc.want || got[0].repository != repository) {
				t.Fatalf("the verification branches of %+v are %+v, want %s of %s alone", *tc.place, got, tc.want, repository)
			}
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("the verification branches of %+v are %+v, want none", *tc.place, got)
			}
		})
	}
}
