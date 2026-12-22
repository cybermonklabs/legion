package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestArchitectTrailerCountsOnlyInsideTheOwnersImplementationRun(t *testing.T) {
	t.Parallel()
	gitPath := attesterTestGit(t)
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	main := repo.Head(t, "main")
	const trailers = "\n\nOmp-Session: owner-session\nLegion-Role: architect"
	before := repo.Commit(t, "work", map[string]string{"note.md": "original wording"}, "Design note"+trailers)
	implemented := repo.Commit(t, "work", map[string]string{"code": "implementation"}, "Implement the change"+trailers)
	after := repo.Commit(t, "work", map[string]string{"note.md": "new wording"}, "Review cleanup"+trailers)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	github := githubrest.Client{Token: "fixture", API: server.URL + "/repos/acme/widgets"}
	for _, tc := range []struct {
		name, base, head, session string
		bases                     []string
		want                      bool
	}{
		{"owner implemented", main, after, "owner-session", []string{before}, true},
		{"unrelated earlier turn", main, before, "owner-session", []string{before}, false},
		{"unrelated later turn", implemented, after, "owner-session", []string{before}, false},
		{"different session", main, after, "another-session", []string{before}, false},
		{"inherited architect commit", main, after, "owner-session", []string{before, implemented}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := []record.OwnerImplementationRange{{Bases: tc.bases, Head: implemented}}
			got, err := anyImplementationCommit(t.Context(), gitPath, github, tc.base, tc.head, tc.session, []string{"implementer"}, runs)
			if err != nil || got != tc.want {
				t.Fatalf("qualified author = %t, error %v; want %t", got, err, tc.want)
			}
		})
	}
	t.Run("an input advances after the owner starts", func(t *testing.T) {
		stored := record.StoredPlan{
			Tasks: []record.PlanTask{
				{Task: "input", State: record.TaskDone, PassedHead: implemented},
				{Task: "owner-work", Needs: []string{"input"}},
			},
			Steps: map[string][]record.PlanStep{
				"input": {{Task: "input", Role: "implementer", Type: stepplan.TypeImplementation}},
			},
		}
		runs := []record.OwnerImplementationRange{{Task: "owner-work", Bases: []string{before}, Head: implemented}}
		matched, err := anyImplementationCommit(t.Context(), gitPath, github, main, implemented, "owner-session", nil, runs)
		if err != nil || !matched {
			t.Fatalf("control without the newer input matched=%t, %v; want match", matched, err)
		}
		stored.ExcludeCurrentOwnerInputs(runs)
		matched, err = anyImplementationCommit(t.Context(), gitPath, github, main, implemented, "owner-session", nil, runs)
		if err != nil || matched {
			t.Fatalf("the commit from a newer input matched=%t, %v; want no match", matched, err)
		}
	})
}

func TestAttesterHistoryUsesGitTrailerRules(t *testing.T) {
	t.Parallel()
	gitPath := attesterTestGit(t)
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	base := repo.Head(t, "main")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	github := githubrest.Client{Token: "fixture", API: server.URL + "/repos/acme/widgets"}
	for _, tc := range []struct {
		name, message string
		want          bool
	}{
		{"Git accepts a mixed trailer paragraph",
			"Implement\n\nOmp-Session: named\nOne plain line\nLegion-Role: builder\nSigned-off-by: A <a@example.test>", true},
		{"the producer appended the sole session after a role already present",
			"Implement\n\nLegion-Role: builder\nOmp-Session: named", true},
		{"attribution quoted only in the body",
			"Document the footer\n\nOmp-Session: named\nLegion-Role: builder\n\nThose are examples.", false},
		{"a later amend preserves the original implementation attribution",
			"Implement\n\nOmp-Session: named\nLegion-Role: builder\nOmp-Session: other\nLegion-Role: reviewer", true},
		{"an amend adds the session but reuses the implementation role",
			"Implement\n\nOmp-Session: other\nLegion-Role: builder\nOmp-Session: named", true},
		{"the named session only reviewed",
			"Implement\n\nOmp-Session: named\nLegion-Role: reviewer", false},
		{"no trailer names the session",
			"Implement\n\nThe note mentions named\n\nOmp-Session: other\nLegion-Role: builder", false},
		{"a role alone gives no author",
			"Implement\n\nThe note mentions named\n\nLegion-Role: builder", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Compare only this commit. A match found by the first case must
			// not leak into the body-only control.
			head := repo.Commit(t, "work", map[string]string{"file": tc.name}, tc.message)
			got, err := anyImplementationCommit(t.Context(), gitPath, github, base, head, "named", []string{"builder"}, nil)
			base = head
			if err != nil || got != tc.want {
				t.Fatalf("Git history author = %t, error %v; want %t", got, err, tc.want)
			}
		})
	}
}

func TestAttesterReadsItsOwnBaseAndOnlyInputsThatItsHeadHolds(t *testing.T) {
	t.Parallel()
	gitPath := attesterTestGit(t)
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	main := repo.Head(t, "main")
	const trailers = "\n\nOmp-Session: named\nLegion-Role: implementer"
	needed := repo.Commit(t, "task-base", map[string]string{"a.txt": "input work"}, "Implement input"+trailers)
	own := repo.Commit(t, "task-base", map[string]string{"b.txt": "attested task work"}, "Implement B")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !repo.Handler(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	github := githubrest.Client{Token: "fixture", API: server.URL + "/repos/acme/widgets"}
	repository, err := ghrepo.Parse("test repository", "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, base, head string
		inputs           []string
		want             bool
	}{
		{"the work below the task base is not part of the task's own diff", "task-base", own, nil, false},
		{"an included needed head counts even below that base", "task-base", own, []string{needed}, true},
		{"a need not yet included does not count", "task-base", main, []string{needed}, false},
		{"a missing base falls back to this repository's default branch", "deleted-base", own, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compareHistory(t.Context(), gitPath, github, repository, record.AttesterHistory{
				Base: tc.base, DefaultBranch: "main", Session: "named", Heads: []string{tc.head}, Inputs: tc.inputs, Roles: []string{"implementer"},
			})
			if err != nil || got != tc.want {
				t.Fatalf("comparison with %s at %s matched=%t, %v; want %t", tc.base, tc.head, got, err, tc.want)
			}
		})
	}
}

func TestAttesterHistoryDoesNotInvokeTheWorkerGitWrapper(t *testing.T) {
	gitPath := attesterTestGit(t)
	launcher := t.TempDir()
	if err := os.WriteFile(filepath.Join(launcher, "git"), []byte("#!/bin/sh\nexit 127\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", launcher)
	message := "Implement\n\nLegion-Role: implementer\nOmp-Session: named"
	got, _, err := authoredRoles(t.Context(), gitPath, message, "named", []string{"implementer"})
	if err != nil || !got {
		t.Fatalf("parse role-first attribution with an unusable worker git on PATH = %t, %v; want true", got, err)
	}
}

func attesterTestGit(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("git is not an absolute executable: %q", path)
	}
	return path
}
