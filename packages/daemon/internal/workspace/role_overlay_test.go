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

func TestRoleOverlayFetchesTheTrustedBaseInsteadOfTheCheckout(t *testing.T) {
	t.Parallel()
	git := fixturegit.Isolated(t, t.TempDir())
	remote := t.TempDir()
	git.Run(remote, fixturegit.InitWorkTree("", "main")...)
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
	base := write("trusted base\n")
	git.Run(remote, "git", "switch", "-qc", "issue")
	issueHead := write("counterfeit issue head\n")
	checkout := t.TempDir()
	git.Run(checkout, "git", "clone", "-q", remote, ".")
	git.Run(checkout, "git", "update-ref", "refs/remotes/origin/main", issueHead)
	git.Run(checkout, "git", "replace", base, issueHead)
	for _, ref := range []string{"main", base} {
		staging := t.TempDir()
		run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
		repo := ghrepo.MustParse("acme/widgets")
		text, err := ReadRoleOverlay(t.Context(), run, staging, GitOrigin{}, repo, ref, "implementer", "fixture-read-token")
		if err != nil || text != "trusted base\n" {
			t.Fatalf("base %q = %q, %v; want trusted base", ref, text, err)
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
}

func TestRoleOverlayReadsASHA256Repository(t *testing.T) {
	t.Parallel()
	git := fixturegit.Isolated(t, t.TempDir())
	remote := t.TempDir()
	git.Run(remote, append(fixturegit.InitWorkTree("", "main"), "--object-format=sha256")...)
	role := filepath.Join(remote, ".legion", "roles", "reviewer.md")
	if err := os.MkdirAll(filepath.Dir(role), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(role, []byte("sha256 base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(remote, "git", "add", ".legion/roles/reviewer.md")
	git.Run(remote, "git", "commit", "-qm", "fixture role")
	head := strings.TrimSpace(git.Run(remote, "git", "rev-parse", "HEAD"))
	if len(head) != 64 {
		t.Fatalf("control: the fixture's head %q is no SHA-256 ID, so the case proves nothing", head)
	}
	for _, base := range []string{"main", head} {
		run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
		text, err := ReadRoleOverlay(t.Context(), run, t.TempDir(), GitOrigin{}, ghrepo.MustParse("acme/widgets"), base, "reviewer", "fixture-read-token")
		if err != nil || text != "sha256 base\n" {
			t.Errorf("base %q = %q, %v; want the SHA-256 repository's role file", base, text, err)
		}
	}
}

func TestTheDefaultBranchIsTheRemotesHead(t *testing.T) {
	t.Parallel()
	git := fixturegit.Isolated(t, t.TempDir())
	remote := t.TempDir()
	git.Run(remote, fixturegit.InitWorkTree("", "trunk")...)
	git.Run(remote, "git", "commit", "-qm", "first", "--allow-empty")
	run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
	branch, err := ReadDefaultBranch(t.Context(), run, t.TempDir(), GitOrigin{}, ghrepo.MustParse("acme/widgets"), "fixture-read-token")
	if err != nil || branch != "trunk" {
		t.Fatalf("default branch = %q, %v; want trunk", branch, err)
	}
}
