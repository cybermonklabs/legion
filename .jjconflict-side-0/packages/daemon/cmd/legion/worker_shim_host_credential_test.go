package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// `legion worker-shim host configure-credential` passes over what a pane left below the shared
// clones and configures every clone beside it. The helper runs as the pane user over
// `repos/github.com`, which that user writes at every level, so a pane may leave there a symlink
// at a clone's name or an owner's, a file at either, a directory with no `.git`, an empty `.git`,
// a name that is no repository's, and a clone whose `.git/config` git cannot read. The helper
// follows no symlink and takes only a directory holding a `.git` directory under a repository's
// name: it answers a passed line for each such entry, naming it and why, a clone line for the
// one clone it rewrote, and a done line with no error, so the daemon's boot goes on. What a
// symlink leads to and the repository under a name that is no repository's keep the
// configuration they had.
func TestTheHelpersCredentialFixUpPassesWhatAPaneLeftBelowTheClones(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	state := t.TempDir()
	root := workspace.CloneRoot(state)
	run := fixturegit.Isolated(t, t.TempDir())
	configOf := func(clone string) string {
		t.Helper()
		return run.Out(clone, git, "--git-dir="+filepath.Join(clone, ".git"), "config", "--list", "--local")
	}
	older := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		run.Run(dir, append([]string{git}, fixturegit.InitWorkTree(dir, "main")[1:]...)...)
		run.Run(dir, git, "--git-dir="+filepath.Join(dir, ".git"), "config", "--add", "credential.helper", "!gh auth git-credential")
		return dir
	}
	write := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(target, path string) string {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mkdir := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(path, 0o750); err != nil {
			t.Fatal(err)
		}
		return path
	}

	clone := older(filepath.Join(root, "acme", "widgets"))
	linkedClone := older(filepath.Join(t.TempDir(), "elsewhere"))
	linkedOwner := filepath.Join(t.TempDir(), "elsewhere")
	ownersClone := older(filepath.Join(linkedOwner, "tools"))
	misnamed := older(filepath.Join(root, "acme", "x.git"))
	broken := older(filepath.Join(root, "acme", "broken"))
	write(filepath.Join(broken, ".git", "config"))
	left := []string{
		link(linkedClone, filepath.Join(root, "acme", "linked")),
		write(filepath.Join(root, "acme", "notes")),
		mkdir(filepath.Join(root, "acme", "nothing")),
		filepath.Dir(mkdir(filepath.Join(root, "acme", "junk", ".git"))),
		misnamed,
		broken,
		link(linkedOwner, filepath.Join(root, "zeta")),
		write(filepath.Join(root, "notes")),
	}
	kept := map[string]string{}
	for _, repository := range []string{linkedClone, ownersClone, misnamed} {
		kept[repository] = configOf(repository)
	}

	h := startHelper(t, hostEnviron(t, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull), paneuser.OpConfigureCredential)
	h.ask(paneuser.Request{Op: paneuser.OpConfigureCredential, Path: os.Getenv("PATH"),
		Body: body(t, paneuser.ConfigureCredentialRequest{StateDir: state, Tools: map[string]string{"git": git}})})
	lines := h.answers()
	if code, said := h.ended(); code != 0 {
		t.Fatalf("the helper exited %d with the lines %q and the standard error %q, want 0", code, lines, said)
	}

	var rewrote, passed []string
	var done *paneuser.ActLine
	for _, raw := range lines {
		var line paneuser.ActLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("read the helper's line %q: %v", raw, err)
		}
		switch {
		case done != nil:
			t.Errorf("the helper wrote %q after its done line", raw)
		case line.Kind == paneuser.LineDone:
			done = &line
		case line.Kind == paneuser.LineClone:
			rewrote = append(rewrote, line.Text)
		case line.Kind == paneuser.LinePassed && line.Error != "":
			passed = append(passed, line.Text)
		default:
			t.Errorf("the helper wrote %q, want clone, passed and done lines alone, each passed line with why", raw)
		}
	}
	if done == nil || done.Error != "" {
		t.Fatalf("the helper answered the done line %+v, want one with no error: a pane cannot stop a boot; it wrote:\n%s", done, strings.Join(lines, "\n"))
	}
	if !slices.Equal(rewrote, []string{clone}) {
		t.Errorf("the helper named the clones %q as rewritten, want %s alone", rewrote, clone)
	}
	slices.Sort(passed)
	slices.Sort(left)
	if !slices.Equal(passed, left) {
		t.Errorf("the helper passed over %q, want each entry the pane left, %q", passed, left)
	}
	if helper := run.Out(clone, git, "--git-dir="+filepath.Join(clone, ".git"), "config", "--get-all", "credential.helper"); !strings.HasSuffix(helper, workspace.GitHubCredentialHelper+"\n") {
		t.Errorf("the credential helper of %s reads %q, want it to end in %q", clone, helper, workspace.GitHubCredentialHelper)
	}
	for repository, before := range kept {
		if after := configOf(repository); after != before {
			t.Errorf("the configuration of %s, which a pane's entry leads to or is, was %q before the fix-up and is %q after it", repository, before, after)
		}
	}
}
