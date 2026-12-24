package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func newReviewFixtureIn(t *testing.T, format string) *reviewFixture {
	t.Helper()
	root := t.TempDir()
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &reviewFixture{t: t, root: root, ws: ws, git: fixturegit.CompiledGit(t), fixture: fixturegit.Isolated(t, root)}
	init := append(fixturegit.InitWorkTree("", "main"), "--object-format="+format)
	init[0] = f.git
	f.fixture.Run(ws.Clone, init...)
	return f
}

func TestReviewReadsASHA256Workspace(t *testing.T) {
	t.Parallel()
	f := newReviewFixtureIn(t, "sha256")
	const name = "docs/notes.txt"
	base := f.commit("base", map[string]string{"README.md": "readme\n"})
	head := f.commit("notes", map[string]string{name: "recorded\n"})
	f.checkout(head)
	if len(head) != 64 {
		t.Fatalf("control: the fixture's head %q is no SHA-256 ID, so the case proves nothing", head)
	}
	if err := os.WriteFile(filepath.Join(f.ws.Dir, name), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head)
	if got, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head); err != nil || string(got) != want {
		t.Errorf("review listing = %q, %v; want Git's listing of the recorded tree %q", got, err, want)
	}
	if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, name); err != nil || string(data) != "recorded\n" {
		t.Errorf("review read of %s = %q, %v; want the recorded bytes", name, data, err)
	}
	full, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	if err != nil || full.From != base || full.Full == "" || string(full.Patch) != f.ordinaryDiff(base, head) {
		t.Errorf("full review diff = %+v, %v; want Git's diff from the merge base %s:\n%s", full, err, base, f.ordinaryDiff(base, head))
	}
	incremental, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, base)
	if err != nil || incremental.From != base || incremental.Full != "" {
		t.Errorf("review diff from the ancestor %s = %+v, %v; want the incremental diff", base, incremental, err)
	}
	if _, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head[:40], name); err == nil || !strings.Contains(err.Error(), "full recorded commit ID") {
		t.Errorf("review read at a SHA-1-length ID in a SHA-256 workspace = %v, want a refusal", err)
	}
}
