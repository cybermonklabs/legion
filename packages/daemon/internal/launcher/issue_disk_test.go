package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
