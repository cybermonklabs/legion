package collect

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A window's pull requests lie in repositories of several owners, and a deployment's broker
// releases the token of one owner a run, so a collection takes a token an owner and carries each
// request the token of the owner of the repository it reads. A repository whose owner the
// collection holds no token of it reads nothing of, and the window lists it among the inputs it
// lacks.
func TestEachGitHubReadCarriesTheTokenOfItsRepositorysOwner(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureOf(t, out, "other/repo-2", "third/repo-3")
	fixture.cfg.GitHubTokens = map[string]string{"acme": fixture.tokens["acme"], "other": fixture.tokens["other"]}
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	owners := map[string]bool{}
	for _, sent := range fixture.github.all() {
		owner, _, _ := strings.Cut(strings.TrimPrefix(sent.path, "/repos/"), "/")
		owners[owner] = true
		if sent.bearer != fixture.tokens[owner] {
			t.Errorf("the collector read %s carrying another token than %s's", sent.path, owner)
		}
	}
	for _, owner := range []string{"acme", "other"} {
		if !owners[owner] {
			t.Errorf("the collector read nothing of %s, so this test proves nothing of the token its reads carry", owner)
		}
	}
	if owners["third"] {
		t.Error("the collector read a repository of third, whose token the collection holds none of")
	}
	if slices.Contains(collected.Repositories, "third/repo-3") {
		t.Errorf("the collection read %v, and it holds no token of third", collected.Repositories)
	}
	want := window.UnreadableInput{Kind: "repository", Subject: "third/repo-3", Reason: "no-token",
		Detail: "no GitHub token of third was given"}
	if !slices.Contains(collected.Unread, want) {
		t.Errorf("the window lacks the inputs %+v, want %+v among them", collected.Unread, want)
	}
}
