package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// layIssueDisk lays an issue pod's disk out under root where provisioning lays it out
// (workspace.Location), since the read's guards derive the shared clone from the workspace's place
// in that layout: a bare origin whose main holds one commit, which adds base.txt; the shared clone
// of it, colocated with jj; and the issue's jj workspace beside it, on main. run runs each command.
// It lives in this file, which no build constraint holds back, since the launcher's read rows are
// linux's alone (workspaceread_test.go's readFixture reads it from here).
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

// squashMergedHead leaves the disk layIssueDisk laid out under root holding one commit origin does
// not: H, the final head of the issue's last pull request, after GitHub squash-merged it and
// deleted its branch. The workspace ws commits H and pushes it as the issue's branch; origin's main
// takes a new commit of H's tree, and the branch goes; and a fetch in ws, which keeps unreachable
// commits as Legion's clones do, deletes the tracked local bookmark with it. The working copy stays
// an empty commit on H, which is no ancestor of origin's main. It answers H.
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
