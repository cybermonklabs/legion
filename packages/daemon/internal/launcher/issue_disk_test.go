package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func layIssueDisk(t *testing.T, run fixturegit.Runner, root string) (clone, ws string) {
	t.Helper()
	located, err := workspace.Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), "legion-208")
	if err != nil {
		t.Fatal(err)
	}
	origin, seed := filepath.Join(root, "origin"), filepath.Join(root, "seed")
	clone, ws = located.Clone, located.Dir
	for _, dir := range []string{filepath.Dir(clone), filepath.Dir(ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run.Run(root, fixturegit.InitBare(origin, "main")...)
	run.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(seed, "git", "add", "base.txt")
	run.Run(seed, "git", "commit", "--quiet", "-m", "base")
	run.Run(seed, "git", "push", "--quiet", origin, "main")
	run.Run(root, "git", "clone", "--quiet", "--no-local", origin, clone)
	run.Run(clone, fixturegit.JJInit(clone, true)...)
	run.Run(clone, "jj", "workspace", "add", ws, "--name", "legion-208", "--revision", "main", "-R", clone)
	return clone, ws
}

func squashMergedHead(t *testing.T, run fixturegit.Runner, root, ws string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ws, "feature.txt"), []byte("the pull request's change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(ws, "jj", "commit", "-m", "the pull request's change")
	merged := run.Run(ws, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	run.Run(ws, "jj", "bookmark", "create", "legion/LEGION-208", "--revision", merged)
	run.Run(ws, "jj", "git", "push", "--bookmark", "legion/LEGION-208")
	origin := "--git-dir=" + filepath.Join(root, "origin")
	squash := run.Run(root, "git", origin, "commit-tree", merged+"^{tree}", "-p", "main", "-m", "the pull request's change (#1)")
	run.Run(root, "git", origin, "update-ref", "refs/heads/main", squash)
	run.Run(root, "git", origin, "update-ref", "-d", "refs/heads/legion/LEGION-208")
	run.Run(ws, "jj", "--config=git.abandon-unreachable-commits=false", "git", "fetch")
	return merged
}
