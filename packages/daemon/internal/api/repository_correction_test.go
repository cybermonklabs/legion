package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testrank"
)

// Only the todo event carries the corrected repository, so the restart must use that event's
// repository rather than starting on the one in the old record.
func TestRepositoryCorrectionFollowsTheChildsDispatchTodo(t *testing.T) {
	h, handlers, statuses := statusHarness(t)
	dispatchStatusMove(t, h, handlers, statuses, statusChild, "backlog")
	if out := recordedChild(t, h, statusChild); out.Repo != "acme/widgets" {
		t.Fatalf("the child out of the workflow = %#v, want it on acme/widgets, the repository Dispatch resolved it to then", out)
	}

	// Dispatch moves the child to another repository the project serves while it is out of the
	// workflow.
	moved := statuses.issues[statusChild]
	moved.ResolvedRepo = "sjawhar/legion"
	statuses.issues[statusChild] = moved

	statuses.moved(statusChild, "todo")
	todo := intake.ObservedIssue(statuses.issues[statusChild])
	todo.Observed, todo.Type, todo.PersonActor, todo.StatusChanged = false, "issue.updated", "fixture-owner", true
	todo.PreparedAgainst = "acme/widgets"
	prepared, err := testRepositories.prepare(t.Context(), todo)
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "corrected-todo", prepared, handlers...); err != nil || applied.Refusal != nil {
		t.Fatalf("the prepared todo = %+v, %v", applied, err)
	}
	settleOwedPasses(t, h.store.Pool(), handlers...)
	testrank.Drain(t, h.store.Pool(), handlers...)

	rerun := recordedChild(t, h, statusChild)
	if rerun == nil {
		t.Fatalf("%s is not recorded", statusChild)
	}
	if rerun.Repo != "sjawhar/legion" || rerun.DefaultBranch != "main" || rerun.GitHubRepo != "sjawhar/legion" {
		t.Fatalf("the child's next run is on %s at %s, spelled %s; want sjawhar/legion at main: the record follows the repository Dispatch resolves it to",
			rerun.Repo, rerun.DefaultBranch, rerun.GitHubRepo)
	}
	if c := rerun.RepoCorrection; c == nil || c.Before != "acme/widgets" {
		t.Fatalf("the correction = %+v, want acme/widgets left at the moment the correction was applied", c)
	}
	if rerun.RepoChange != nil {
		t.Fatalf("the waiting change after the rerun = %+v, want none: Legion serves the repository, so the correction applied it", rerun.RepoChange)
	}
	if rerun.Generation != 2 || rerun.Phase != phase.Planning {
		t.Fatalf("the child's record after its Dispatch todo = %#v, want its next run (generation 2) planning on the corrected repository", rerun)
	}
}
