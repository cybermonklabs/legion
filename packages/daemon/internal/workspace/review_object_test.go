package workspace

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestReviewObjectVerifierRequiresTheRequestedIdentity(t *testing.T) {
	git := fixturegit.CompiledGit(t)
	dir := t.TempDir()
	const id = "ce013625030ba8dba906f756967f9e9ca394464a"
	if err := verifyReviewObject(t.Context(), git, dir, id, "blob", []byte("hello\n")); err != nil {
		t.Fatalf("the requested blob: %v", err)
	}
	if err := verifyReviewObject(t.Context(), git, dir, id, "blob", []byte("other\n")); err == nil {
		t.Fatal("different bytes passed as the requested blob")
	}
}

func TestReviewFileUsesTheRecordedCommitNotTheWorkingCopy(t *testing.T) {
	root := t.TempDir()
	workspace, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspace.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	fixture.Run(workspace.Clone, init...)
	const name = "notes.txt"
	if err := os.WriteFile(filepath.Join(workspace.Clone, name), []byte("recorded\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(workspace.Clone, git, "add", "--", name)
	fixture.Run(workspace.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "Record the review file")
	head := fixture.Run(workspace.Clone, git, "rev-parse", "HEAD")
	commit := []byte(fixture.Raw(workspace.Clone, git, "cat-file", "commit", head))
	if err := verifyReviewObject(t.Context(), git, root, head, "commit", commit); err != nil {
		t.Fatalf("verify the recorded commit: %v", err)
	}
	const wrongCommit = "1000000000000000000000000000000000000001"
	if err := verifyReviewObject(t.Context(), git, root, wrongCommit, "commit", commit); err == nil {
		t.Fatal("the recorded commit passed under the wrong digest")
	}
	fixture.Run(workspace.Clone, git, "worktree", "add", "--detach", workspace.Dir, head)
	if err := os.WriteFile(filepath.Join(workspace.Dir, name), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadReviewFile(t.Context(), git, workspace.Dir, head, name)
	if err != nil || string(data) != "recorded\n" {
		t.Fatalf("read the recorded file: bytes %q, error %v", data, err)
	}
}

func TestReviewDiffIgnoresWorkspaceDisplaySettings(t *testing.T) {
	root := t.TempDir()
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	fixture.Run(ws.Clone, init...)
	writeCommit := func(changed string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws.Clone, "notes.txt"), []byte("context\n"+changed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.Run(ws.Clone, git, "add", "--", "notes.txt")
		fixture.Run(ws.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", changed)
		return fixture.Run(ws.Clone, git, "rev-parse", "HEAD")
	}
	fork := writeCommit("before")
	base := writeCommit("base advanced")
	fixture.Run(ws.Clone, git, "switch", "--detach", fork)
	head := writeCommit("after")
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, head)
	fixture.Run(ws.Clone, git, "config", "diff.context", "0")
	const want = "\n context\n-before\n+after\n"
	if ordinary := fixture.Out(ws.Dir, git, "diff", fork, head); strings.Contains(ordinary, "\n context\n") || !strings.Contains(ordinary, "\n-before\n+after\n") {
		t.Fatalf("ordinary Git ignored the fixture's diff.context setting: %s", ordinary)
	}
	patch, err := ReadReviewPullDiff(t.Context(), git, ws.Dir, base, head, "")
	if err != nil || !strings.Contains(string(patch), want) {
		t.Fatalf("verified diff = %q, error %v; want changes with unchanged context", patch, err)
	}
	if !strings.Contains(string(patch), "--- a/notes.txt\n+++ b/notes.txt\n") {
		t.Fatalf("verified diff did not identify both paths: %s", patch)
	}
}

func TestReviewFetchFillsTheSharedStoreWithoutChangingRefsOrCheckout(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin")
	if err := os.Mkdir(origin, 0o700); err != nil {
		t.Fatal(err)
	}
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(ws.Clone), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	fixture.Run(origin, init...)
	const name = "notes.txt"
	commit := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(origin, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.Run(origin, git, "add", "--", name)
		fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "Record file")
		return fixture.Run(origin, git, "rev-parse", "HEAD")
	}
	fork := commit("fork\n")
	stale := commit("stale tracking ref\n")
	fixture.Run(root, git, "clone", "--no-local", origin, ws.Clone)
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, stale)
	fixture.Run(ws.Clone, git, "pack-refs", "--all")
	head := commit("pinned\n")
	fixture.Run(origin, git, "checkout", "--detach", fork)
	base := commit("forge base\n")
	if local := fixture.Run(ws.Clone, git, "rev-parse", "refs/remotes/origin/main"); local != stale {
		t.Fatalf("local tracking ref = %s, want stale tip %s", local, stale)
	}
	for _, id := range []string{base, head} {
		if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", id); err == nil {
			t.Fatalf("fixture already has %s before the review fetch", id)
		}
	}
	refs := fixture.Out(ws.Clone, git, "for-each-ref")
	trace := filepath.Join(root, "cold-negotiation.log")
	run := NewRunnerIn(append(fixture.Env, "GIT_TRACE_PACKET="+trace), CommandTimeout, map[string]string{"git": git})
	err = PrepareReviewObjects(t.Context(), run, git, ws.Dir, base, head, ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wire, []byte("> have "+stale+"\n")) {
		t.Fatal("fetch did not negotiate from the existing clone's packed default tip")
	}
	if data, err := ReadReviewFile(t.Context(), git, ws.Dir, head, name); err != nil || string(data) != "pinned\n" {
		t.Fatalf("fetched file = %q, %v", data, err)
	}
	patch, err := ReadReviewPullDiff(t.Context(), git, ws.Dir, base, head, "")
	if err != nil || !strings.Contains(string(patch), "\n-fork\n+pinned\n") {
		t.Fatalf("forge-based diff = %q, %v", patch, err)
	}
	ordinary := fixture.Out(ws.Dir, git, "diff", "refs/remotes/origin/main..."+head, "--", name)
	if !strings.Contains(ordinary, "\n-stale tracking ref\n+pinned\n") || ordinary == string(patch) {
		t.Fatalf("stale tracking ref did not give a different diff: %s", ordinary)
	}
	const missingPrevious = "1000000000000000000000000000000000000001"
	full, err := ReadReviewPullDiff(t.Context(), git, ws.Dir, base, head, missingPrevious)
	if err != nil || !bytes.Equal(full, patch) {
		t.Fatalf("diff with an absent previous review = %q, %v; want the verified pull request diff %q", full, err, patch)
	}
	if fixture.Out(ws.Clone, git, "for-each-ref") != refs || fixture.Run(ws.Dir, git, "rev-parse", "HEAD") != stale {
		t.Fatal("the review fetch moved a shared ref or the implementer's checkout")
	}
}

func TestReviewPreparationFillsMissingAncestry(t *testing.T) {
	root := t.TempDir()
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	origin := filepath.Join(root, "origin")
	fixture.Run(root, append(init, origin)...)
	commit := func(message string) string {
		t.Helper()
		fixture.Run(origin, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-m", message)
		return fixture.Run(origin, git, "rev-parse", "HEAD")
	}
	base := commit("base")
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	fixture.Run(root, git, "clone", "--no-local", origin, ws.Clone)
	fixture.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, base)
	parent := commit("parent")
	head := commit("head")
	fixture.Run(ws.Clone, git, "fetch", "--no-tags", "--no-write-fetch-head", "--depth=1", origin, head)
	fixture.Run(ws.Clone, git, "cat-file", "-e", base)
	fixture.Run(ws.Clone, git, "cat-file", "-e", head)
	if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", parent); err == nil {
		t.Fatal("fixture unexpectedly has the intermediary commit")
	}
	refs := fixture.Out(ws.Clone, git, "for-each-ref")
	run := NewRunnerIn(fixture.Env, CommandTimeout, map[string]string{"git": git})
	originRead := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
	if err := PrepareReviewObjects(t.Context(), run, git, ws.Dir, base, head, originRead); err != nil {
		t.Fatalf("prepare endpoints whose intermediary commit must be fetched: %v", err)
	}
	fixture.Run(ws.Clone, git, "cat-file", "-e", parent)
	if fixture.Out(ws.Clone, git, "for-each-ref") != refs {
		t.Fatal("the review fetch changed shared refs")
	}

	// A later fetch can negotiate from the complete, already held pinned tip.
	next := commit("next head")
	trace := filepath.Join(root, "negotiation.log")
	run = NewRunnerIn(append(fixture.Env, "GIT_TRACE_PACKET="+trace), CommandTimeout, map[string]string{"git": git})
	if err := PrepareReviewObjects(t.Context(), run, git, ws.Dir, head, next, originRead); err != nil {
		t.Fatalf("prepare next head: %v", err)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("> have "+head+"\n")) {
		t.Errorf("fetch did not offer the complete pinned tip %s in negotiation", head)
	}
}
