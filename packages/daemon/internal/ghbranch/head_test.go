package ghbranch

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
)

func serveRepo(t *testing.T, g *githubtest.GitRepo) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !g.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// Head reads an actual branch and identifies a missing ref.
func TestHeadReadsTheCommitABranchStandsAt(t *testing.T) {
	g := githubtest.GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	repo := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	c := g.Commit(t, "legion/ACME-1.c", map[string]string{"c.txt": "c\n"}, "c")
	if got, err := Head(ctx, widgets(api), repo, "legion/ACME-1.c"); err != nil || got != c {
		t.Fatalf("Head(legion/ACME-1.c) = %q, %v; want %s", got, err, c)
	}
	if got, err := Head(ctx, widgets(api), repo, "legion/ACME-1.gone"); got != "" || !NoBranch(err) || !strings.Contains(err.Error(), "legion/ACME-1.gone") {
		t.Fatalf("Head of a branch GitHub lacks = %q, %v; want an error naming it", got, err)
	}
}
