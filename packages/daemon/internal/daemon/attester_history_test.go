package daemon

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestArchitectTrailerCountsOnlyInsideTheOwnersImplementationRun(t *testing.T) {
	t.Parallel()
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
			got, err := anyImplementationCommit(t.Context(), github, tc.base, tc.head, tc.session, []string{"implementer"}, runs)
			if err != nil || got != tc.want {
				t.Fatalf("qualified author = %t, error %v; want %t", got, err, tc.want)
			}
		})
	}
}
