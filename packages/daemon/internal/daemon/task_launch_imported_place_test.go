package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// importedIssuePlaces lists the place keys an imported launch can name for the issue's own workspace, with
// the place keys of other workspaces that must stay apart. The import of the release before's runs
// (legacyTaskWorkflow.placement) names the issue's workspace by the run's branch, which is the issue's
// branch, or by the task's key where the run named no branch; Dispatch names it by the issue's key.
func importedIssuePlaces(issue, task string) []struct {
	name, key string
	issues    bool
} {
	return []struct {
		name, key string
		issues    bool
	}{
		{"the issue's key, as Dispatch names it", issue, true},
		{"the issue's branch, as the import names a run on it", claim.IssueBranch(issue), true},
		{"the task's key, as the import names a run with no branch", task, true},
		{"another issue's branch", claim.IssueBranch("LEGION-73"), false},
		{"another task's key", "default/b", false},
	}
}

func TestAnImportedLaunchGoesOnInTheSessionTheBootResumed(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-72", "default/a"
	repository := ghrepo.MustParse("example-org/source")
	worker := claim.Token("legion-legion-legion-72-task-imported")
	locator := runtime.Locator{Claim: worker, Incarnation: "pod-1/2"}
	// The boot resumed the release before's worker: its process is generation 2, while the import
	// held the launch at the generation the release before ran, 1.
	resumed := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Token: worker, Session: "ses_implementer",
		Generation: 2, Locator: &locator, WorkingRepository: &repository, State: supervise.StateReady,
		SessionRun: supervise.SessionRun{Role: claim.RoleImplementer}}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: task, Attempt: "imported-attempt", Launch: 1},
		Claim: worker, Session: resumed.Session, TeamRun: "team", ProcessGeneration: 1, BindingID: "imported-binding"}
	for _, place := range importedIssuePlaces(issue, task) {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			attempt := dispatch.WorkflowAttempt{ID: launch.Attempt, TaskKey: task, TeamRun: launch.TeamRun,
				Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: resumed.Session, Agent: string(worker),
					Placement: &report.Placement{Workspace: "issue", PlaceKey: place.key, Repository: repository.String()}}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
			matches := taskSessionPlacementMatches(snapshot, resumed, []store.SavedTaskLaunch{launch}, launch, attempt, repository.String())
			if place.issues && !matches {
				t.Fatalf("the launch the import placed at %+v did not match the session the boot resumed in %s's own workspace: "+
					"runSelectedTask sets replaceSession %q, leaves the binding's session empty and returns where the held session "+
					"is not the binding's, so it never gives the launch to the session and the resumed worker never gets its step",
					*attempt.Launches[0].Placement, issue, "the live session is not in this task's bound workspace")
			}
			if !place.issues && matches {
				t.Fatalf("the session in %s's own workspace was given a launch placed at %+v, another workspace", issue, *attempt.Launches[0].Placement)
			}
		})
	}
}

// The resumed worker holds the imported launch at its process's generation, and that launch's attempt
// is no longer current (Dispatch made the next attempt, or receipted its report). The next attempt of
// the task goes to the same claim, and its launch has no placement yet, so the daemon places it at the
// issue's key. Both launches are in the issue's own workspace, so the worker keeps its session, as it
// does between two launches that Dispatch placed (TestNativeSessionReuseChecksPlacementAndOutsideCustodyIndependently).
func TestTheNextLaunchKeepsTheSessionThatHeldAnImportedLaunch(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-72", "default/a"
	repository := ghrepo.MustParse("example-org/source")
	worker := claim.Token("legion-legion-legion-72-task-imported")
	locator := runtime.Locator{Claim: worker, Incarnation: "pod-1/2"}
	resumed := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Token: worker, Session: "ses_implementer",
		Generation: 2, Locator: &locator, WorkingRepository: &repository, State: supervise.StateReady,
		SessionRun: supervise.SessionRun{Role: claim.RoleImplementer}}
	held := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: task, Attempt: "imported-attempt", Launch: 1},
		Claim: worker, Session: resumed.Session, TeamRun: "team", BindingID: "imported-binding",
		ProcessGeneration: resumed.Generation, ProcessLocator: &locator}
	retry := dispatch.WorkflowAttempt{ID: "retry-attempt", TaskKey: task, TeamRun: "team", Previous: held.Attempt}
	next := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: task, Attempt: retry.ID, Launch: 1},
		Claim: worker, TeamRun: "team"}
	for _, place := range importedIssuePlaces(issue, task) {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			imported := dispatch.WorkflowAttempt{ID: held.Attempt, TaskKey: task, TeamRun: "team",
				Launches: []dispatch.WorkflowLaunch{{Number: held.Launch, Session: resumed.Session, Agent: string(worker),
					Placement: &report.Placement{Workspace: "issue", PlaceKey: place.key, Repository: repository.String()}}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{imported, retry}}
			matches := taskSessionPlacementMatches(snapshot, resumed, []store.SavedTaskLaunch{held}, next, retry, repository.String())
			if place.issues && !matches {
				t.Fatalf("the session that held the launch placed at %q is not kept for the next launch at the issue's key %q, "+
					"both %s's own workspace: runSelectedTask replaces the session (%q)",
					place.key, issue, issue, "the live session is not in this task's bound workspace")
			}
			if !place.issues && matches {
				t.Fatalf("the session that held a launch placed at %q, another workspace, was kept for the next launch at %q", place.key, issue)
			}
		})
	}
}

// nonmergingIssueBranches makes the same comparison as taskSessionPlacementMatches
// (verification_branch_entries.go:130), so it must read the same three names as the issue's own
// workspace.
func TestAnImportedImplementationOnTheIssuesWorkspaceIsANonmergingIssueBranch(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-72", "default/a"
	merges := false
	for _, place := range importedIssuePlaces(issue, task) {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			snapshot := dispatch.WorkflowSnapshot{Issue: issue,
				Plan:  &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "a", Role: "implementer", Repository: "example-org/source", Merges: &merges}}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: "a", Key: task, Role: "implementer", Attempt: "imported-attempt"}},
				Attempts: []dispatch.WorkflowAttempt{{ID: "imported-attempt", TaskKey: task, Launches: []dispatch.WorkflowLaunch{{Number: 1,
					Placement: &report.Placement{Workspace: "issue", PlaceKey: place.key, Repository: "example-org/source"}}}}},
			}
			var want []verificationTaskBranch
			if place.issues {
				want = []verificationTaskBranch{{id: "a", repository: "example-org/source", branch: claim.IssueBranch(issue)}}
			}
			if got := nonmergingIssueBranches(snapshot); !slices.Equal(got, want) {
				t.Fatalf("the nonmerging implementation whose launch the import placed at %+v names the branches %+v, want %+v",
					*snapshot.Attempts[0].Launches[0].Placement, got, want)
			}
		})
	}
}
