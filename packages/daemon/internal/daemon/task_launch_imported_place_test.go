package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The release before kept no task branch (plan_tasks.branch is unknown at releaseBeforeMigration), so
// each running step worked the issue's own copy. The import's launch of that step comes back in the
// step's resumed session, a later process generation than the one the import recorded.
func TestAnImportedLaunchOfTheReleaseBeforeMatchesItsResumedSession(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-72", "ses_implementer_legion-72"
	repository, err := ghrepo.Parse("test repository", "example-org/source")
	if err != nil {
		t.Fatal(err)
	}
	var source legacyTaskWorkflow
	source.Issue.GitHubRepo = repository.String()
	task := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "a", Role: "implementer"}, Generation: 1, LegacyTask: "a", Place: 1, Kind: "step"}
	placeOf := func(branch string) *report.Placement {
		return source.placement(issue, task, store.LegacyTaskRun{Generation: 1, Task: "a", Kind: "step", Place: 1, Branch: branch})
	}
	// The key Dispatch holds an imported issue launch to is the issue's branch on the wire
	// (envoy workflowstore/task_import.go validateContinuingLaunch): legion/<issue>.
	const issueBranch = "legion/LEGION-72"
	if got := placeOf(""); got.Workspace != "issue" || got.PlaceKey != issueBranch || got.Repository != repository.String() {
		t.Fatalf("the import placed a run with no branch at %+v, want the issue workspace on %s, the key Dispatch holds an imported issue launch to",
			got, issueBranch)
	}
	identity := claim.TaskLaunch{Issue: issue, Task: "default/a", Attempt: "imported-attempt", Launch: 1}
	for _, tc := range []struct {
		name  string
		place *report.Placement
		held  bool
		match bool
	}{
		{name: "the import's place of a run with no branch matches the resumed session", place: placeOf(""), match: true},
		{name: "the import's place of a run on the issue's branch matches the resumed session", place: placeOf(issueBranch), match: true},
		{name: "the import's place held by this generation matches the native place of the issue", place: placeOf(""), held: true, match: true},
		{name: "a run in its own worktree does not match the issue's session", place: placeOf("legion/LEGION-72.a")},
		{name: "another issue's branch does not match", place: placeOf("legion/LEGION-71")},
		{name: "a persisted issue-workspace placement at its exact task key matches", match: true,
			place: &report.Placement{Workspace: "issue", PlaceKey: identity.Task, Repository: repository.String()}},
		{name: "a placement at a sibling task key does not match",
			place: &report.Placement{Workspace: "issue", PlaceKey: "default/b", Repository: repository.String()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := repository
			state := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Session: session, Generation: 2,
				WorkingRepository: &recorded}
			attempt := dispatch.WorkflowAttempt{ID: identity.Attempt, TaskKey: identity.Task,
				Launches: []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: tc.place}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
			launch := store.SavedTaskLaunch{TaskLaunch: identity, Session: session, ProcessGeneration: 1}
			var held []store.SavedTaskLaunch
			if tc.held {
				// The import's launch holds the live process; the next launch is a native one Dispatch placed on the issue.
				held = []store.SavedTaskLaunch{{TaskLaunch: identity, Session: session, ProcessGeneration: state.Generation}}
				next := claim.TaskLaunch{Issue: issue, Task: "default/b", Attempt: "native-attempt", Launch: 1}
				native := dispatch.WorkflowAttempt{ID: next.Attempt, TaskKey: next.Task, Launches: []dispatch.WorkflowLaunch{{Number: 1,
					Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository.String()}}}}
				snapshot.Attempts = append(snapshot.Attempts, native)
				attempt, launch = native, store.SavedTaskLaunch{TaskLaunch: next}
			}
			if got := taskSessionPlacementMatches(snapshot, state, held, launch, attempt, repository.String()); got != tc.match {
				t.Fatalf("placement match of %+v = %t, want %t", *tc.place, got, tc.match)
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
