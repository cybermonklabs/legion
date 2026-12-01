package workspace

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// Each removal of a file that the pack of refs/jj and the stale-lock sweeps remove, one row each,
// acts only inside its repository's git directory, whatever directory of that git directory a role
// replaced with a symlink to a directory outside it.
//
// The inventory was made from the diff of this package and internal/launcher against the main
// they were written on, less the tests: each call that deletes a file (os.Remove, removeStaleLock,
// the launcher sweep's remove through decide) and each git command that deletes files, and what
// each reaches:
//
//   - the pack itself, git pack-refs --include refs/jj/* (PackRefsCommand, run by the launcher's
//     sweep), whose prune deletes each loose ref it packed under .git/refs/jj, at any depth, and
//     each directory that empties;
//   - the launcher's cleanup after a stopped pack, which removes what PackLeftoversOf answers:
//     .git/packed-refs.lock, .git/packed-refs.new and each *.lock under .git/refs/jj;
//   - the launcher's sweep, which removes what GitLocksOf answers: each *.lock under .git but its
//     worktrees, those of the workspace's own worktree entry, and .git/packed-refs.new;
//   - workspace-init's RemoveStaleGitLocks, which removes the same list through removeStaleLock;
//   - removeLocksUnder, which removes each *.lock under a git directory and its top-level
//     packed-refs.new, as the review clone's refresh calls it on <review clone>/.git;
//   - RemoveStaleCacheLocks, which calls removeLocksUnder on the repository cache's bare
//     repository and then removes each objects/pack/tmp_* there.
//
// The launcher's two rows run here through the reads they remove what those answer of, each answer
// removed as the launcher's decide removes it; the pack's row through the command PackRefsCommand
// answers, run by the real git. internal/launcher's TestRefPackFollowsNoLink drives the sweep's own
// pass over a linked directory under refs/jj.
//
// For each row, each directory a removed path passes through below the repository (the git
// directory, refs, refs/jj and a directory under refs/jj) is moved aside in its turn and a symlink
// to it left in its place, as a role that can write the volume could. The directory moved aside
// then also holds a file of each kind any row removes, at its top and below jj/ and keep/: a
// packed-refs.new, a packed-refs.lock, an x.lock, a tmp_pack_x under objects/pack, and files that
// each hold a commit id of the repository, as a loose ref does. After the removal, every file of
// that directory is there with its content. A removal may refuse the linked directory or pass over
// it; either removes nothing outside.
func TestEachRemovalFollowsNoLink(t *testing.T) {
	t.Parallel()
	// A row answers a removal over the workspace and its repository's git directory, and runs it.
	rows := map[string]func(t *testing.T, ws Workspace, gitDir string){
		"the pack, git pack-refs as PackRefsCommand answers it": func(t *testing.T, ws Workspace, _ string) {
			args, env, dir, err := PackRefsCommand(ws)
			if err != nil {
				return
			}
			runner := fixturegit.Isolated(t, t.TempDir()).With(env...)
			_, _ = runner.Try(dir, append([]string{fixturegit.CompiledGit(t)}, args...)...)
		},
		"the launcher's cleanup after a stopped pack, what PackLeftoversOf answers": func(t *testing.T, ws Workspace, gitDir string) {
			paths, err := PackLeftoversOf(ws)
			if err != nil {
				return
			}
			removeAnswered(t, gitDir, paths)
		},
		"the launcher's sweep, what GitLocksOf answers": func(t *testing.T, ws Workspace, gitDir string) {
			paths, _, err := GitLocksOf(ws)
			if err != nil {
				return
			}
			removeAnswered(t, gitDir, paths)
		},
		"workspace-init's RemoveStaleGitLocks": func(t *testing.T, ws Workspace, _ string) {
			_ = RemoveStaleGitLocks(ws, time.Now(), func(string) {})
		},
		"the review clone's refresh, removeLocksUnder on its .git": func(t *testing.T, _ Workspace, gitDir string) {
			_ = removeLocksUnder(gitDir, time.Now(), func(string) {}, "a test's sweep")
		},
		"the repository cache's RemoveStaleCacheLocks": func(t *testing.T, _ Workspace, gitDir string) {
			_ = RemoveStaleCacheLocks(gitDir, time.Now(), func(string) {})
		},
	}
	for row, remove := range rows {
		for _, linked := range []string{".", "refs", "refs/jj", "refs/jj/keep"} {
			t.Run(row+"/"+linkedName(linked), func(t *testing.T) {
				t.Parallel()
				ws, gitDir, commit := linkRepository(t)
				path := filepath.Join(gitDir, filepath.FromSlash(linked))
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.Rename(path, outside); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
				plantDecoys(t, outside, commit)
				before := filesUnder(t, outside)
				remove(t, ws, gitDir)
				after := filesUnder(t, outside)
				for name, content := range before {
					if got, ok := after[name]; !ok || got != content {
						t.Errorf("%s removed or changed %s outside the repository, through the link %s (there: %t)", row, filepath.Join(outside, name), path, ok)
					}
				}
			})
		}
	}
}

// linkedName is the name a row gives the directory it links: the git directory for ".".
func linkedName(linked string) string {
	if linked == "." {
		return "a linked git directory"
	}
	return "a linked " + linked
}

// linkRepository is a real git repository with one commit at the clone of a workspace laid out as
// Location lays one out, and loose refs under refs/jj/keep at that commit, as jj writes them:
// the workspace, the repository's git directory, and the commit.
func linkRepository(t *testing.T) (Workspace, string, string) {
	t.Helper()
	ws := packLayout(t)
	gitDir := filepath.Join(ws.Clone, ".git")
	if err := os.Remove(gitDir); err != nil {
		t.Fatal(err)
	}
	setup := fixturegit.Isolated(t, t.TempDir())
	setup.Run(ws.Clone, fixturegit.InitWorkTree(ws.Clone, "main")...)
	setup.Run(ws.Clone, "git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "base")
	commit := setup.Run(ws.Clone, "git", "rev-parse", "HEAD")
	for _, name := range []string{"k1", "k2", "k3"} {
		setup.Run(ws.Clone, "git", "update-ref", "refs/jj/keep/"+name, commit)
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "objects", "pack"), 0o755); err != nil {
		t.Fatal(err)
	}
	return ws, gitDir, commit
}

// plantDecoys writes into dir, at its top and below jj/ and keep/, a file of each kind a removal
// of the inventory removes, and under objects/pack a partial pack.
func plantDecoys(t *testing.T, dir, commit string) {
	t.Helper()
	files := map[string]string{"objects/pack/tmp_pack_x": "partial\n"}
	for _, sub := range []string{"", "jj", "keep", "jj/keep"} {
		for name, content := range map[string]string{
			"packed-refs.new":  "new\n",
			"packed-refs.lock": "lock\n",
			"x.lock":           "x\n",
			"ref1":             commit + "\n",
			"ref2":             commit + "\n",
		} {
			files[filepath.Join(sub, name)] = content
		}
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// filesUnder is each regular file under dir, by its path from dir, with its content, read without
// following a link.
func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		files[relative] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// removeAnswered removes each of paths, as the launcher's decide removes what its read answered,
// and first fails the row for any of them whose directory is not inside gitDir once each link is
// resolved: an answer through a link is a removal outside the repository.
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

// setOf is paths as a set.
func setOf(paths []string) map[string]bool {
	set := make(map[string]bool, len(paths))
	for _, path := range paths {
		set[path] = true
	}
	return set
}
