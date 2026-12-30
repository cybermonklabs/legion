package daemon

import (
	"cmp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const importedPlacementIssue = "LEGION-72"

var importedPlacementRepository = ghrepo.MustParse("example-org/source")

func importedPlacement(branch string, pull int) *report.Placement {
	var source legacyTaskWorkflow
	source.Issue.GitHubRepo = importedPlacementRepository.String()
	run := store.LegacyTaskRun{Branch: branch, PRNumber: pull}
	if pull > 0 {
		run.PRRepo = importedPlacementRepository.String()
	}
	return source.placement(importedPlacementIssue, legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "a"}}, run)
}

// The release before left task a's step running in the issue's tree. The import gives its attempt a
// launch, and Dispatch keeps that launch's placement for the attempt's later launches unless one ends
// on a checkout mismatch. After the upgrade the boot resumes the role's recorded session in the
// issue's tree at a new generation, so no launch the daemon holds binds the live process. The launch
// that goes on must still find the session in its workspace: otherwise runSelectedTask neither reuses
// the session the imported launch holds nor replaces it, and the step's prompt never comes
// (TestAnIssueOfOneTaskGoesOnAcrossTheRelease).
func TestAnImportedLaunchMatchesTheSessionTheBootResumedInTheIssuesTree(t *testing.T) {
	t.Parallel()
	const issue, session = importedPlacementIssue, "ses_implementer_legion-72"
	for _, tc := range []struct {
		name  string
		place *report.Placement
		tree  string
		match bool
	}{
		{name: "a step left running with no counted start, which has no branch", place: importedPlacement("", 0), match: true},
		{name: "a counted step on the issue's branch", place: importedPlacement(claim.IssueBranch(issue), 0), match: true},
		{name: "a launch Dispatch placed in the issue's workspace", match: true,
			place: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: importedPlacementRepository.String()}},
		{name: "a step on its task's own branch", place: importedPlacement(claim.TaskBranch(issue, "a"), 0)},
		{name: "an issue workspace keyed by another issue",
			place: &report.Placement{Workspace: "issue", PlaceKey: "LEGION-71", Repository: importedPlacementRepository.String()}},
		{name: "an issue workspace keyed by another issue's branch",
			place: &report.Placement{Workspace: "issue", PlaceKey: claim.IssueBranch("LEGION-71"), Repository: importedPlacementRepository.String()}},
		{name: "an issue workspace keyed by another task",
			place: &report.Placement{Workspace: "issue", PlaceKey: "default/z", Repository: importedPlacementRepository.String()}},
		{name: "a session resumed in another issue's tree", place: importedPlacement("", 0), tree: "LEGION-71"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			identity := claim.TaskLaunch{Issue: issue, Task: importedTaskKey(dispatch.WorkflowTask{ID: "a"}), Attempt: "imported-attempt", Launch: 1}
			attempt := dispatch.WorkflowAttempt{ID: identity.Attempt, TaskKey: identity.Task,
				Launches: []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: session, Placement: tc.place}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
			imported := store.SavedTaskLaunch{TaskLaunch: identity, Session: session, ProcessGeneration: 1}
			recorded := importedPlacementRepository
			resumed := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Session: session, Generation: 2,
				WorkingRepository: &recorded}
			if tc.tree != "" {
				resumed.Tree = tc.tree
			}
			got := taskSessionPlacementMatches(snapshot, resumed, []store.SavedTaskLaunch{imported}, imported, attempt, importedPlacementRepository.String())
			if got != tc.match {
				t.Fatalf("the session resumed in %s matches the launch placed at %+v: %t, want %t", resumed.Tree, *tc.place, got, tc.match)
			}
		})
	}
}

// The live process of a launch the import placed in the issue's tree serves the issue's next task in
// that tree. The two placements name the same workspace with different keys, so the session is kept.
func TestTheProcessOfAnImportedLaunchServesTheNextTaskInTheIssuesTree(t *testing.T) {
	t.Parallel()
	const issue, session = importedPlacementIssue, "ses_implementer_legion-72"
	worktree := &report.Placement{Workspace: "worktree", PlaceKey: issue + "/default/b", Repository: importedPlacementRepository.String()}
	for _, tc := range []struct {
		name       string
		live, next *report.Placement
		repository string
		match      bool
	}{
		{name: "after a step with no counted start", live: importedPlacement("", 0), match: true},
		{name: "after a counted step on the issue's branch", live: importedPlacement(claim.IssueBranch(issue), 0), match: true},
		{name: "after a step on its task's own branch", live: importedPlacement(claim.TaskBranch(issue, "a"), 0)},
		{name: "into a worktree of the next task", live: importedPlacement("", 0), next: worktree},
		{name: "in another repository", live: importedPlacement("", 0), repository: "example-org/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repository := cmp.Or(tc.repository, importedPlacementRepository.String())
			next := tc.next
			if next == nil {
				next = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repository}
			}
			held := claim.TaskLaunch{Issue: issue, Task: importedTaskKey(dispatch.WorkflowTask{ID: "a"}), Attempt: "imported-attempt", Launch: 1}
			wanted := claim.TaskLaunch{Issue: issue, Task: "default/b", Attempt: "next-attempt", Launch: 1}
			attempt := dispatch.WorkflowAttempt{ID: wanted.Attempt, TaskKey: wanted.Task,
				Launches: []dispatch.WorkflowLaunch{{Number: wanted.Launch, Placement: next}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{
				{ID: held.Attempt, TaskKey: held.Task, Launches: []dispatch.WorkflowLaunch{{Number: held.Launch, Session: session, Placement: tc.live}}},
				attempt,
			}}
			recorded := ghrepo.MustParse(repository)
			live := supervise.Claim{Issue: issue, Tree: issue, Role: claim.RoleImplementer, Session: session, Generation: 2, WorkingRepository: &recorded}
			holding := store.SavedTaskLaunch{TaskLaunch: held, Session: session, ProcessGeneration: live.Generation}
			got := taskSessionPlacementMatches(snapshot, live, []store.SavedTaskLaunch{holding}, store.SavedTaskLaunch{TaskLaunch: wanted}, attempt, repository)
			if got != tc.match {
				t.Fatalf("the process placed at %+v matches the next launch at %+v in %s: %t, want %t", *tc.live, *next, repository, got, tc.match)
			}
		})
	}
}

// An implementer task that the import placed in the issue's tree works on the issue's branch, so a
// Verification check that names that branch is told to the architect as for any task there.
func TestAnImportedTaskInTheIssuesTreeNamesTheIssuesBranchForVerification(t *testing.T) {
	t.Parallel()
	const issue = importedPlacementIssue
	for _, tc := range []struct {
		name  string
		place *report.Placement
		want  []string
	}{
		{name: "a step left running with no counted start", place: importedPlacement("", 0), want: []string{claim.IssueBranch(issue)}},
		{name: "a counted step on the issue's branch", place: importedPlacement(claim.IssueBranch(issue), 0), want: []string{claim.IssueBranch(issue)}},
		{name: "a step on its task's own branch", place: importedPlacement(claim.TaskBranch(issue, "a"), 0)},
		{name: "a step with a pull request of its own", place: importedPlacement(claim.IssueBranch(issue), 7)},
		{name: "an issue workspace keyed by another task", place: &report.Placement{Workspace: "issue", PlaceKey: "default/z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			merges := false
			task := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: &merges}
			key := importedTaskKey(task)
			snapshot := dispatch.WorkflowSnapshot{Issue: issue,
				Plan:     &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{task}},
				Tasks:    []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: key, Role: task.Role, Attempt: "imported-attempt"}},
				Attempts: []dispatch.WorkflowAttempt{{ID: "imported-attempt", TaskKey: key, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: tc.place}}}},
			}
			var got []string
			for _, branch := range nonmergingIssueBranches(snapshot) {
				got = append(got, branch.branch)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the branches told for Verification with task a placed at %+v: %v, want %v", *tc.place, got, tc.want)
			}
		})
	}
}
