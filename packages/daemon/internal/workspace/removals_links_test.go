package workspace

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
)

func TestEachRemovalFollowsNoLink(t *testing.T) {
	t.Parallel()
	template, objects := removalRepository(t)
	outside := fixturegit.Outside{Objects: objects, Tables: fixturegit.ReftableTables(t)}
	operations := []struct {
		name string
		run  func(t *testing.T, ws Workspace, gitDir string)
	}{
		{"KeepPackDirectories, the dot-file's write", func(t *testing.T, ws Workspace, _ string) {
			_ = KeepPackDirectories(ws)
		}},
		{"PackLeftoversOf, removed as the launcher's cleanup after a stopped pack removes it", func(t *testing.T, ws Workspace, gitDir string) {
			if paths, err := PackLeftoversOf(ws); err == nil {
				removeAnswered(t, gitDir, paths)
			}
		}},
		{"GitLocksOf, removed as the launcher's sweep removes it", func(t *testing.T, ws Workspace, gitDir string) {
			if paths, _, err := GitLocksOf(ws); err == nil {
				removeAnswered(t, gitDir, paths)
			}
		}},
		{"RemoveStaleGitLocks, workspace-init's", func(t *testing.T, ws Workspace, _ string) {
			_ = RemoveStaleGitLocks(ws, time.Now(), func(string) {})
		}},
		{"RemoveStaleCacheLocks, the repository cache's start", func(t *testing.T, _ Workspace, gitDir string) {
			_ = RemoveStaleCacheLocks(gitDir, time.Now(), func(string) {})
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()
			for _, path := range fixturegit.GitLayout {
				for _, redirect := range path.Redirects() {
					t.Run(path.Label()+", "+redirect.String(), func(t *testing.T) {
						t.Parallel()
						ws := packLayout(t)
						gitDir := filepath.Join(ws.Clone, ".git")
						fixturegit.CopyTree(t, template, gitDir)
						planted := outside.Plant(t, gitDir, path, redirect)
						before := fixturegit.Snapshot(t, planted.Outside)
						what := operation.name + " over " + path.Label() + " (" + path.Source + "), " + redirect.String() + ","
						fixturegit.ReturnsWithin(t, planted.FIFO, what, func() { operation.run(t, ws, gitDir) })
						fixturegit.RequireUnchanged(t, what, planted.Outside, before)
					})
				}
			}
		})
	}
}

func removalRepository(t *testing.T) (string, fixturegit.Objects) {
	t.Helper()
	repository := filepath.Join(t.TempDir(), "repository")
	setup := fixturegit.Isolated(t, t.TempDir())
	setup.Run(filepath.Dir(repository), fixturegit.InitWorkTree(repository, "main")...)
	setup.Run(repository, "git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "base")
	base := setup.Run(repository, "git", "rev-parse", "HEAD")
	for i := range 3 {
		setup.Run(repository, "git", "update-ref", "refs/jj/keep/k"+strconv.Itoa(i), base)
	}
	gitDir := filepath.Join(repository, ".git")
	objects := fixturegit.SplitObjects(setup, gitDir, base)
	setup.Run(repository, "git", "update-ref", "refs/jj/keep/l0", objects.Loose)
	return gitDir, objects
}

func removeAnswered(t *testing.T, gitDir string, paths []string) {
	t.Helper()
	real, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		real = gitDir
	}
	for _, path := range slices.Sorted(maps.Keys(setOf(paths))) {
		if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil && dir != real && !strings.HasPrefix(dir, real+string(filepath.Separator)) {
			t.Errorf("the read answered %s, whose directory is %s, outside the git directory %s", path, dir, real)
		}
		_ = os.Remove(path)
	}
}

func setOf(paths []string) map[string]bool {
	set := make(map[string]bool, len(paths))
	for _, path := range paths {
		set[path] = true
	}
	return set
}
