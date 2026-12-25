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
)

const placedRevision = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"

func placedLaunch(workspace string, chose *string) taskLaunchSpec {
	placement := report.Placement{Workspace: workspace, PlaceKey: "S1-2", Repository: "acme/widgets", Revision: placedRevision}
	if workspace != "issue" {
		placement.PlaceKey += "/block-b"
	}
	return taskLaunchSpec{Task: "block-b", Placement: placement,
		Definition: dispatch.WorkflowTask{ID: "b", BlockID: "block-b", Role: "implementer", Workspace: chose}}
}

// A task's process starts where its launch binding placed it: the place Dispatch answers for the
// attempt, so a later launch of the attempt starts where the first did whatever the definition
// says. A copy of the task's own is of the task's branch, made at the binding's revision.
func TestATaskLaunchStartsWhereItsBindingPlacedIt(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-2", Role: claim.RoleImplementer}
	chose := func(workspace string) *string { return &workspace }
	own := func(kind runtime.PlaceKind) runtime.Place {
		return runtime.Place{Kind: kind, Task: "block-b", Branch: "legion/S1-2.b", At: placedRevision}
	}
	for _, tc := range []struct {
		name   string
		launch taskLaunchSpec
		want   runtime.Place
	}{
		{"absent", placedLaunch("issue", nil), runtime.Place{Kind: runtime.PlaceIssue}},
		{"issue", placedLaunch("issue", chose("issue")), runtime.Place{Kind: runtime.PlaceIssue}},
		{"worktree", placedLaunch("worktree", chose("worktree")), own(runtime.PlaceWorktree)},
		{"pod", placedLaunch("pod", chose("pod")), own(runtime.PlacePod)},
		{"a worktree binding of a definition that says issue", placedLaunch("worktree", chose("issue")), own(runtime.PlaceWorktree)},
		{"an issue binding of a definition that says pod", placedLaunch("issue", chose("pod")), runtime.Place{Kind: runtime.PlaceIssue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), tc.launch), c)
			if err != nil {
				t.Fatalf("SpawnSpec: %v", err)
			}
			if spec.Place != tc.want {
				t.Fatalf("the launch's place = %+v, want %+v", spec.Place, tc.want)
			}
		})
	}
	if spec, err := s.SpawnSpec(withTaskLaunch(t.Context(), placedLaunch("elsewhere", nil)), c); err == nil {
		t.Fatalf("a binding that names no place gave the spawn spec %+v, want an error", spec.Place)
	}
}

// The task text of a launch in a copy of the task's own names that copy's branch, so the role
// works on the branch its process starts in; a launch in the issue's copy names no such line.
func TestATaskInItsOwnCopyIsToldItsBranch(t *testing.T) {
	t.Parallel()
	launch := store.SavedTaskLaunch{}
	launch.Issue, launch.Task, launch.Attempt, launch.Launch = "S1-2", "block-b", "attempt-1", 1
	for _, tc := range []struct {
		workspace string
		line      string
	}{
		{"issue", ""},
		{"worktree", "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
		{"pod", "Working copy: your own, on branch legion/S1-2.b; your process starts in it."},
	} {
		t.Run(tc.workspace, func(t *testing.T) {
			placed := placedLaunch(tc.workspace, nil)
			text := taskLaunchText(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{Definition: placed.Definition}, launch, placed.Placement)
			var lines []string
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "Working copy:") {
					lines = append(lines, line)
				}
			}
			if tc.line == "" && len(lines) != 0 || tc.line != "" && (len(lines) != 1 || lines[0] != tc.line) {
				t.Fatalf("the task text's working copy lines = %q, want %q; text:\n%s", lines, tc.line, text)
			}
		})
	}
}
