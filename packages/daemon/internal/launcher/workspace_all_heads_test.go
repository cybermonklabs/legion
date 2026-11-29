package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		if !got.AllHeads {
			t.Fatalf("launcher did not affirm the requested all-head proof: %+v", got)
		}
		return got
	}
	if got := read(); got.Count != 0 || got.Changed || got.Head == "" {
		t.Fatalf("clean disk = %+v, want no work", got)
	}
	if err := os.WriteFile(filepath.Join(ws, "published-work"), []byte("published\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(ws, "jj", "describe", "-m", "published work")
	run.Run(ws, "jj", "bookmark", "create", "published", "--revision", "@")
	run.Run(ws, "jj", "git", "push", "--bookmark", "published")
	run.Run(ws, "jj", "new")
	if got := read(); got.Count != 0 || got.Changed {
		t.Fatalf("disk after an ordinary bookmark push = %+v, want no work; hidden jj snapshots are not unpublished work", got)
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
	run.Run(ws, "git", "push", "--quiet", "origin", side+":refs/heads/saved-side")
	run.Run(ws, "jj", "git", "fetch", "--remote", "origin")
	if got := read(); got.Count != 0 || got.Changed {
		t.Fatalf("disk after every head was pushed = %+v, want no work", got)
	}
	// These commits never enter jj's index. A revset that silently resolves no
	// commit_id for them is not evidence that the Git refs contain no work.
	tree := run.Run(clone, "git", "rev-parse", "refs/remotes/origin/main^{tree}")
	for _, ref := range []string{"refs/archive/raw", "refs/stash", "refs/notes/paused"} {
		raw := run.Run(clone, "git", "commit-tree", tree, "-p", side, "-m", "raw work at "+ref)
		run.Run(clone, "git", "update-ref", ref, raw)
		if got := read(); !slices.Contains(got.Commits, raw) {
			t.Fatalf("Git-only ref %s = %+v, want unpublished commit %s kept", ref, got, raw)
		}
		run.Run(clone, "git", "push", "--quiet", "origin", raw+":refs/heads/saved-"+raw)
		run.Run(clone, "git", "fetch", "--quiet", "origin")
	}
	if got := read(); got.Count != 0 || got.Changed {
		t.Fatalf("disk after every Git-only ref was pushed = %+v, want no work", got)
	}
	detached := run.Run(clone, "git", "commit-tree", tree, "-p", side, "-m", "work on a detached Git worktree HEAD")
	run.Run(clone, "git", "worktree", "add", "--quiet", "--detach", filepath.Join(root, "detached"), detached)
	if got := read(); !slices.Contains(got.Commits, detached) {
		t.Fatalf("detached Git worktree HEAD = %+v, want unpublished commit %s kept", got, detached)
	}
	run.Run(clone, "git", "push", "--quiet", "origin", detached+":refs/heads/saved-detached")
	run.Run(clone, "git", "fetch", "--quiet", "origin")
	if got := read(); got.Count != 0 || got.Changed {
		t.Fatalf("disk after the detached HEAD was pushed = %+v, want no work", got)
	}
	run.Run(ws, "jj", "describe", "-m", "a paused role's unpublished description")
	described := run.Run(ws, "jj", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	if got := read(); !slices.Contains(got.Commits, described) {
		t.Fatalf("unpublished described empty commit = %+v, want %s kept", got, described)
	}
}
