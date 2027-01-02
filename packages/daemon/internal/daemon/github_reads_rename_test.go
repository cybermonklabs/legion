package daemon

import (
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

type readRenameGitHub struct {
	url   string
	repo  string
	mu    sync.Mutex
	paths []string
	heads []string
	calls []string
}

func (g *readRenameGitHub) assertAddressed(t *testing.T, repo, branch string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.paths) == 0 {
		t.Fatalf("GitHub was asked nothing at all, want a read of %s", repo)
	}
	owner := ghrepo.MustParse(repo).Owner()
	for _, path := range g.paths {
		if named := strings.Join(strings.Split(path, "/")[:2], "/"); named != repo {
			t.Errorf("GitHub was asked about %s, want %s: a record's name is no address once the repository has moved", named, repo)
		}
	}
	for _, bearer := range g.calls {
		if want := "Bearer implement-app-token-for-" + owner; bearer != want {
			t.Errorf("a read carried %q, want %q: the token is minted for the owner whose installation holds the repository", bearer, want)
		}
	}
	for _, head := range g.heads {
		if want := owner + ":" + branch; head != want {
			t.Errorf("a listing filtered on head %q, want %q: the owner of the heads is the one GitHub serves", head, want)
		}
	}
}
