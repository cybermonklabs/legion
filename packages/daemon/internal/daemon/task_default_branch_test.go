package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A legacy task's bare ref must not block default or move when default starts.
// The control is the same test with the branch-collision refusal restored: version 2 returns 409
// instead of 200, even though the incumbent's open pull request remains available on its own ref.
func TestDefaultStartsBesideTheLegacyBranchAndKeepsItsRefAfterRestart(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	bare := "legion/" + r.key
	defaultRef := bare + ".default"
	initial := tasksPlan{
		order: []string{"a", "integrate"}, needs: map[string][]string{"integrate": {"a"}},
		steps: map[string]string{"a": "implementer:a reviewer", "integrate": "tester reviewer"},
	}
	artifact := r.document("plan.md", r.planText(initial))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan version 1: %d %s", status, body)
	}
	r.repo.Commit(t, bare, map[string]string{"legacy.txt": "Earlier work\n"}, "work on the legacy branch")
	if result, err := r.st.Pool().Exec(t.Context(), `update plan_tasks set branch = $2
		where issue = $1 and generation = 1 and task = 'a'`, r.key, bare); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("seed task a's legacy branch: %s, %v", result, err)
	}
	r.openGate(phase.Implementing)
	incumbent := r.takeStarts("a")["a"]
	step, _ := taskStepOf(incumbent.prompt)
	if step.branch != bare {
		t.Fatalf("task a started on %q, want its bare ref %q", step.branch, bare)
	}
	r.implement(incumbent.agent, step)
	pulls := r.repo.PullRequests()
	if len(pulls) != 1 || pulls[0].State != "open" || pulls[0].Head != bare || pulls[0].Base != "main" {
		t.Fatalf("incumbent pull requests before adding default: %+v, want one open from %s into main", pulls, bare)
	}
	originalPull, originalHead := pulls[0], r.repo.Head(t, bare)
	if originalHead == "" || originalHead == r.repo.Head(t, "main") {
		t.Fatalf("the incumbent's ref must hold work that a reset to main would lose: %s", originalHead)
	}
	if got := r.repo.Head(t, defaultRef); got != "" {
		t.Fatalf("default's ref already exists before adding the task: %q", got)
	}

	revised := tasksPlan{
		order: []string{"default", "a", "integrate"}, needs: map[string][]string{"integrate": {"a", "default"}},
		steps: map[string]string{"a": "implementer:a reviewer", "default": "implementer:d reviewer", "integrate": "tester reviewer"},
	}
	var written struct {
		Version struct{ Number int } `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
		map[string]string{"name": "plan.md", "content": r.planText(revised)}, http.StatusCreated, &written)
	if written.Version.Number != 2 {
		t.Fatalf("revised plan has version %d, want 2", written.Version.Number)
	}
	register := func() {
		t.Helper()
		status, body := r.registerPlan(artifact, 2)
		if status != http.StatusOK {
			t.Fatalf("register plan version 2 with an incumbent on %s: %d %s", bare, status, body)
		}
		var answer api.PlanRegisterResponse
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode register_plan version 2 answer %q: %v", body, err)
		}
		if answer.Plan.Version != 2 {
			t.Fatalf("register plan answered version %d, want 2", answer.Plan.Version)
		}
	}
	register()
	r.takeStarts("default")
	if got := r.told["default"]; got != r.copyFor(defaultRef) || got.dir == r.told["a"].dir {
		t.Fatalf("default started in %+v; want its own working copy on %s, not %+v", got, defaultRef, r.told["a"])
	}
	defaultHead := r.repo.Head(t, defaultRef)
	if defaultHead == "" || defaultHead == originalHead {
		t.Fatalf("default's ref %s has head %q, want a ref distinct from the incumbent's work at %s", defaultRef, defaultHead, originalHead)
	}
	check := func() {
		t.Helper()
		for id, branch := range map[string]string{"a": bare, "default": defaultRef} {
			var stored string
			err := r.st.Pool().QueryRow(t.Context(), `select p.branch from plan_tasks p join issues i
				on p.issue = i.key and p.generation = i.generation where p.issue = $1 and p.task = $2`, r.key, id).Scan(&stored)
			if err != nil || stored != branch {
				t.Errorf("stored branch of %s = %q, %v; want %q", id, stored, err, branch)
			}
		}
		if got := r.repo.Head(t, bare); got != originalHead {
			t.Errorf("incumbent ref %s moved from %s to %q", bare, originalHead, got)
		}
		if got := r.repo.Head(t, defaultRef); got != defaultHead {
			t.Errorf("default ref %s moved from %s to %q", defaultRef, defaultHead, got)
		}
		if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0] != originalPull {
			t.Errorf("incumbent pull request changed: got %+v, want %+v", pulls, originalPull)
		}
		var branch, base, state string
		err := r.st.Pool().QueryRow(t.Context(), `select branch, base, state from pull_requests
			where issue = $1 and number = $2`, r.key, originalPull.Number).Scan(&branch, &base, &state)
		if err != nil || branch != originalPull.Head || base != originalPull.Base || state != originalPull.State {
			t.Errorf("stored incumbent pull request #%d = %s into %s (%s), %v; want %s into %s (%s)",
				originalPull.Number, branch, base, state, err, originalPull.Head, originalPull.Base, originalPull.State)
		}
	}
	check()
	r.restartAttestation()
	r.waitBoots(2)
	register()
	check()
}
