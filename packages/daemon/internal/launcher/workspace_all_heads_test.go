package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A pause's clean-disk proof must include a side head that no working copy or
// bookmark reaches, and a commit reachable only through a nonstandard Git ref.
func TestTheLauncherReadsEveryHeadBeforeAPauseHeldDiskCanGo(t *testing.T) {
	root := t.TempDir()
	run := fixturegit.Isolated(t, filepath.Join(root, "home"))
	located, err := workspace.Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), "legion-208")
	if err != nil {
		t.Fatal(err)
	}
	remote, seed, clone, ws := filepath.Join(root, "origin"), filepath.Join(root, "seed"), located.Clone, located.Dir
	for _, dir := range []string{filepath.Dir(clone), filepath.Dir(ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run.Run(root, fixturegit.InitBare(remote, "main")...)
	run.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "base"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(seed, "git", "add", "base")
	run.Run(seed, "git", "commit", "--quiet", "-m", "base")
	run.Run(seed, "git", "push", "--quiet", remote, "main")
	run.Run(root, "git", "clone", "--quiet", "--no-local", remote, clone)
	run.Run(clone, fixturegit.JJInit(clone, true)...)
	run.Run(clone, "jj", "workspace", "add", ws, "--name", "legion-208", "--revision", "main", "-R", clone)
	g := newSessionRig(t, Config{Workspace: ws})
	read := func() shimwire.WorkspaceWorkResult {
		t.Helper()
		var request shimwire.WorkspaceWork
		if err := json.Unmarshal([]byte(`{"id":"all-heads","issue":"LEGION-208","timeoutMs":120000,"allHeads":true}`), &request); err != nil {
			t.Fatal(err)
		}
		got, ok := g.roleConn.answer(request).(shimwire.WorkspaceWorkResult)
		if !ok || !got.OK {
			t.Fatalf("all-head read = %+v, want a successful launcher read", got)
		}
		return got
	}
	if got := read(); got.Count != 0 || got.Changed || got.Head == "" {
		t.Fatalf("clean disk = %+v, want no work", got)
	}
	if err := os.WriteFile(filepath.Join(ws, "side-work"), []byte("unpublished\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(ws, "jj", "describe", "-m", "side-head work")
	side := run.Run(ws, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	run.Run(ws, "jj", "new", "main")
	if got := read(); got.Count == 0 || !slices.Contains(got.Commits, side) {
		t.Fatalf("unbookmarked side head = %+v, want unpublished commit %s kept", got, side)
	}
	// Git can retain a commit that jj's visible heads do not name at all.
	run.Run(ws, "git", "update-ref", "refs/archive/pause-work", side)
	run.Run(ws, "jj", "abandon", side)
	if got := read(); got.Count == 0 || !slices.Contains(got.Commits, side) {
		t.Fatalf("nonstandard Git ref = %+v, want unpublished commit %s kept", got, side)
	}
	for n, id := range read().Commits {
		run.Run(ws, "git", "push", "--quiet", "origin", id+":refs/heads/saved-"+strconv.Itoa(n))
	}
	run.Run(ws, "jj", "git", "fetch", "--remote", "origin")
	if got := read(); got.Count != 0 || got.Changed {
		t.Fatalf("disk after every head was pushed = %+v, want no work", got)
	}
	run.Run(ws, "jj", "describe", "-m", "a paused role's unpublished description")
	described := run.Run(ws, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	if got := read(); !slices.Contains(got.Commits, described) {
		t.Fatalf("unpublished described empty commit = %+v, want %s kept", got, described)
	}
}
