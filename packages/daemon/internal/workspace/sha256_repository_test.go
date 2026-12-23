package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// objectFormats are the object formats a repository Legion works can be in, one subtest each.
// Legion is told neither: each step reads it from the repository.
var objectFormats = []string{"sha1", "sha256"}

// formatOrigin is a bare repository in one object format standing in for GitHub: remote, whose
// default branch, main, holds head, one commit pushed from work, a work tree of the same format.
type formatOrigin struct {
	t      *testing.T
	format string
	remote string
	work   string
	head   string
}

// newFormatOrigin makes a formatOrigin of format, its one commit adding README.md.
func newFormatOrigin(t *testing.T, format string) *formatOrigin {
	t.Helper()
	root := t.TempDir()
	setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
	o := &formatOrigin{t: t, format: format, remote: filepath.Join(root, "remote.git"), work: filepath.Join(root, "work")}
	setup.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", o.remote)
	setup.Run(root, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main", o.work)
	setup.Run(o.work, "git", "remote", "add", "origin", o.remote)
	o.head = o.commit("README.md", "the origin's first file\n")
	return o
}

// commit writes content to file in the work tree, commits it on main and pushes main to the
// remote, and answers the commit's id.
func (o *formatOrigin) commit(file, content string) string {
	o.t.Helper()
	setup := fixturegit.Runner{TB: o.t, Env: setupEnvironment()}
	if err := os.WriteFile(filepath.Join(o.work, file), []byte(content), 0o644); err != nil {
		o.t.Fatal(err)
	}
	setup.Run(o.work, "git", "add", "--", file)
	setup.Run(o.work, "git", "commit", "--quiet", "-m", "add "+file)
	setup.Run(o.work, "git", "push", "--quiet", "origin", "main")
	return setup.Run(o.work, "git", "rev-parse", "HEAD")
}

// runner is a recordingRunner whose GitHub is the origin.
func (o *formatOrigin) runner() *recordingRunner {
	o.t.Helper()
	return &recordingRunner{t: o.t, remote: o.remote, timeout: testTimeout, tools: testTools(o.t)}
}

// requireCloneOf fails unless the shared clone is in the origin's object format, holds origin's
// main at the origin's head, and jj names that head as main@origin.
func (o *formatOrigin) requireCloneOf(clone string) {
	o.t.Helper()
	if format := runSetup(o.t, clone, "git", "rev-parse", "--show-object-format"); strings.TrimSpace(format) != o.format {
		o.t.Errorf("the clone's object format is %q, want its origin's %s", strings.TrimSpace(format), o.format)
	}
	if head := strings.TrimSpace(runSetup(o.t, clone, "git", "rev-parse", "refs/remotes/origin/main")); head != o.head {
		o.t.Errorf("the clone's origin/main is %s, want the origin's head %s", head, o.head)
	}
	if head := commitOf(o.t, clone, "main@origin"); head != o.head {
		o.t.Errorf("jj names main@origin %s, want the origin's head %s", head, o.head)
	}
}

// An issue pod's clone, filled from GitHub with no repository cache, is in its origin's object
// format: it holds the origin's head, and jj names it.
func TestAnIssuePodCloneTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), origin.runner(), req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

// The repository cache's first fill is in its origin's object format, and an issue pod's clone
// fills from what the cache streams, verified in that format, and is in it too.
func TestTheCacheTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			fetch := fetchRequest(t)
			if err := Fetch(context.Background(), run, fetch); err != nil {
				t.Fatalf("the cache's first fill from a %s origin: %v", format, err)
			}
			cache := filepath.Join(fetch.Root, "acme", "widgets.git")
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--show-object-format")); got != format {
				t.Errorf("the cache's object format is %q, want its origin's %s", got, format)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); got != origin.head {
				t.Errorf("the cache's main is %s, want the origin's head %s", got, origin.head)
			}
			served := &fakeCache{body: cacheTar(t, cache)}
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), served.serve(t), testCacheToken, newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from the %s cache: %v", format, err)
			}
			if served.tarAsked != 1 {
				t.Errorf("the cache's tar was asked for %d times, want the clone filled from it once", served.tarAsked)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

// A workspace of an issue pod's clone of either format whose working copy has no real parent
// commit, its @- the root commit whose id is all zeros in the clone's format, restores its lost
// git worktree entry with jj's own unborn ref and an empty index.
func TestProvisionRestoresAWorkspaceWithNoRealParentCommitInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), origin.runner(), req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			other := filepath.Join(t.TempDir(), "other")
			runSetup(t, working.Clone, "jj", "workspace", "add", "--name", "other", "-r", "root()", other, "-R", working.Clone)
			admin := gitWorktreeAdmin(t, other)
			if err := os.RemoveAll(admin); err != nil {
				t.Fatal(err)
			}
			var logged []string
			err = restoreGitWorktree(context.Background(), NewRunner(procgroup.NoReaper, testTimeout, testTools(t)), Workspace{Dir: other, Clone: working.Clone}, func(line string) {
				logged = append(logged, line)
			})
			if err != nil {
				t.Fatalf("restore a workspace with no real parent commit: %v", err)
			}
			if head, err := os.ReadFile(filepath.Join(admin, "HEAD")); err != nil || strings.TrimSpace(string(head)) != rootHeadRef {
				t.Errorf("HEAD = %q (%v), want %q", head, err, rootHeadRef)
			}
			if got := strings.TrimSpace(runSetup(t, other, "git", "status", "--porcelain")); got != "" {
				t.Errorf("git status in the restored workspace = %q, want empty", got)
			}
			if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "fresh, with no real commit yet") }) {
				t.Errorf("provisioning logged no fresh restoration: %q", logged)
			}
		})
	}
}
