package githubrest

import (
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// A commit-list compare reads the commits the head holds that the base lacks, oldest first,
// with GitHub's ahead_by. A diverged base contributes none of its own commits to that list.
func TestCompareCommitsReadsTheDifferenceOldestFirst(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	oldest := repo.Commit(t, "feature/head", map[string]string{"first.txt": "first\n"}, "First change")
	newest := repo.Commit(t, "feature/head", map[string]string{"second.txt": "second\n"}, "Second change")
	base := repo.Commit(t, "main", map[string]string{"base.txt": "base\n"}, "Default branch change")
	var requests atomic.Int32
	api := githubtest.Server(t, githubtest.Spec{
		Token:  "token",
		Record: func(*http.Request) { requests.Add(1) },
		Handle: func(w http.ResponseWriter, r *http.Request) {
			if !repo.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	client := Client{Token: "token", API: api + "/repos/acme/widgets"}
	for _, refs := range []struct{ base, head string }{{"main", "feature/head"}, {base, newest}} {
		got, err := client.CompareCommits(t.Context(), refs.base, refs.head)
		if err != nil || got.AheadBy != 2 || !slices.Equal(got.Commits, []ComparedCommit{{SHA: oldest}, {SHA: newest}}) {
			t.Fatalf("CompareCommits(%s, %s) = %+v, %v; want the two head-only commits oldest first and ahead_by 2", refs.base, refs.head, got, err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("two single-page comparisons sent %d requests; want one request each", got)
	}
}

// A commit-list compare follows GitHub's next page on the API's own origin, including its
// repository-id route, and keeps ahead_by from the first page beside the combined commit list.
func TestCompareCommitsReadsEveryPageGitHubAnswers(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	var api string
	api = githubtest.Server(t, githubtest.Spec{Token: "token", Handle: func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Query().Get("per_page") != "100" {
			githubtest.Unexpected(t, w, r)
			return
		}
		switch {
		case r.URL.Path == "/repos/acme/widgets/compare/base/ref...head/ref" && r.URL.Query().Get("page") == "":
			w.Header().Set("Link", "<"+api+"/repositories/42/compare/base/ref...head/ref?per_page=100&page=2>; rel=\"next\"")
			w.Write([]byte(`{"ahead_by":2,"commits":[{"sha":"oldest"}]}`))
		case r.URL.Path == "/repositories/42/compare/base/ref...head/ref" && r.URL.Query().Get("page") == "2":
			w.Write([]byte(`{"ahead_by":2,"commits":[{"sha":"newest"}]}`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	client := Client{Token: "token", API: api + "/repos/acme/widgets"}
	got, err := client.CompareCommits(t.Context(), "base/ref", "head/ref")
	if err != nil || got.AheadBy != 2 || !slices.Equal(got.Commits, []ComparedCommit{{SHA: "oldest"}, {SHA: "newest"}}) {
		t.Fatalf("CompareCommits across two pages = %+v, %v; want both commits oldest first and ahead_by 2", got, err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("a two-page comparison sent %d requests; want one request per page", got)
	}
}
