package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestRoleOverlayUsesDefaultBranchInDaemonGitNotTheCheckout(t *testing.T) {
	t.Parallel()
	git := fixturegit.Isolated(t, t.TempDir())
	remote := t.TempDir()
	git.Run(remote, fixturegit.InitWorkTree("", "trunk")...)
	role := filepath.Join(remote, ".legion", "roles", "implementer.md")
	if err := os.MkdirAll(filepath.Dir(role), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(text string) string {
		t.Helper()
		if err := os.WriteFile(role, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		git.Run(remote, "git", "add", ".legion/roles/implementer.md")
		git.Run(remote, "git", "commit", "-qm", "fixture role")
		return git.Run(remote, "git", "rev-parse", "HEAD")
	}
	base := write("trusted default overlay\n")
	git.Run(remote, "git", "switch", "-qc", "issue")
	issueHead := write("counterfeit issue head\n")
	git.Run(remote, "git", "update-ref", "refs/heads/HEAD", issueHead)
	git.Run(remote, "git", "switch", "-q", "trunk")
	checkout := t.TempDir()
	git.Run(checkout, "git", "clone", "-q", remote, ".")
	git.Run(checkout, "git", "update-ref", "refs/remotes/origin/trunk", issueHead)
	git.Run(checkout, "git", "replace", base, issueHead)
	staging := t.TempDir()
	run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
	repo := ghrepo.MustParse("acme/widgets")
	text, err := ReadRoleOverlay(t.Context(), run, staging, GitOrigin{}, repo, "implementer", "fixture-read-token")
	if err != nil || text != "trusted default overlay\n" {
		t.Fatalf("overlay = %q, %v; want the origin's default branch, not the branch named HEAD or the checkout", text, err)
	}
	var fetches int
	for _, command := range run.commands {
		if command.Dir != staging || command.Timeout <= 0 || !slices.Contains(command.Argv, "--no-replace-objects") ||
			!slices.Contains(command.Env, "GIT_NO_LAZY_FETCH=1") || !slices.Contains(command.Env, "GIT_CONFIG_GLOBAL=/dev/null") {
			t.Fatalf("Git read did not isolate the checkout: %v %q", command.Argv, command.Dir)
		}
		if slices.Contains(command.Argv, "fetch") {
			fetches++
			if !slices.Contains(command.Argv, GitHubURL(repo)) || strings.Contains(strings.Join(command.Argv, " "), "fixture-read-token") {
				t.Fatal("fetch must use the configured repository without any credential in argv")
			}
		}
	}
	if fetches != 1 {
		t.Fatalf("fetches = %d, want one trusted fetch", fetches)
	}
}
