package workspace

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// newVirtualRigOnGitCache is newVirtualRig whose pod's cache is a git cache: the remote served as
// acme/widgets by fixturegit's GitCache, which admits the provisioning token as Basic auth.
func newVirtualRigOnGitCache(t *testing.T) *virtualRig {
	t.Helper()
	r := newVirtualRig(t)
	r.gitCache = fixturegit.ServeGitCache(t, testInstallationToken, map[string]string{"acme/widgets": r.run.remote})
	return r
}

// requireGitCacheOnly holds a provision on the rig's git cache to having read it, each request
// under Basic auth of the provisioning token, and to having asked none of the repository cache's
// routes of it.
func (r *virtualRig) requireGitCacheOnly() {
	r.t.Helper()
	r.gitCache.Admitted(r.t, "/acme/widgets/")
	for _, request := range r.gitCache.Requests() {
		if base := path.Base(request.Path); base == "independent" || base == "healthz" || base == "tar" || base == "packs" {
			r.t.Errorf("the git cache was asked the repository cache's %s", request.Path)
		}
	}
}

// On a git cache a virtual provision answers the fork point from the cache's default branch with
// git, as it answers it from the repository cache's POST /v1/independent (TestProvisionVirtualWritesNoFileForNewIssue,
// TestForkPointWithTwoBoundaryParents): a branch the daemon made at an older main is mounted at
// that commit with no file written; a branch that merged main twice is mounted at the newer main
// commit, its own commits beyond the shallow boundary taken out as commits the default branch does
// not reach; and a branch whose two main parents hold neither the other is checked out instead,
// naming the git cache.
func TestVirtualForkPointFromAGitCache(t *testing.T) {
	t.Parallel()
	t.Run("a branch at an older main", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRigOnGitCache(t)
		start := r.history.git("rev-parse", "HEAD")
		r.history.git("branch", "legion/WIDGETS-42", start)
		r.history.push("legion/WIDGETS-42")
		r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
		r.history.push("main")

		working := r.provision()
		r.requireVirtual(working, start, start)
		if written := r.run.written(); len(written) != 0 {
			t.Errorf("the vws add wrote %v, want nothing", written)
		}
		r.requireGitCacheOnly()
	})
	t.Run("merged main twice", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRigOnGitCache(t)
		base := r.history.git("rev-parse", "HEAD")
		r.history.on("legion/WIDGETS-42", base)
		r.history.write(map[string]*string{"i1.txt": new("i1\n")}, "i1")
		r.history.on("main", "")
		r.history.write(map[string]*string{"m2.txt": new("m2\n")}, "m2")
		r.history.on("legion/WIDGETS-42", "")
		r.history.merge("main")
		r.history.write(map[string]*string{"i2.txt": new("i2\n")}, "i2")
		r.history.on("main", "")
		newest := r.history.write(map[string]*string{"m3.txt": new("m3\n")}, "m3")
		r.history.on("legion/WIDGETS-42", "")
		r.history.merge("main")
		branch := r.history.write(map[string]*string{"i3.txt": new("i3\n")}, "i3")
		r.history.on("main", "")
		r.history.write(map[string]*string{"m4.txt": new("m4\n")}, "m4")
		r.history.push("main", "legion/WIDGETS-42")

		working := r.provision()
		r.requireVirtual(working, newest, branch)
		if written, want := r.run.written(), wantUpper(t, r.run.remote, newest, branch); !maps.Equal(written, want) {
			t.Errorf("the vws add wrote %v, want diff(%s, branch) %v", written, newest, want)
		}
		r.requireGitCacheOnly()
	})
	t.Run("two independent main parents", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRigOnGitCache(t)
		base := r.history.git("rev-parse", "HEAD")
		r.history.on("side", base)
		side := r.history.write(map[string]*string{"side.txt": new("side\n")}, "side")
		r.history.on("main", "")
		ahead := r.history.write(map[string]*string{"ahead.txt": new("ahead\n")}, "ahead")
		r.history.on("legion/WIDGETS-42", base)
		r.history.write(map[string]*string{"i1.txt": new("i1\n")}, "i1")
		r.history.merge(ahead, side)
		r.history.on("main", "")
		r.history.merge("side")
		r.history.push("main", "legion/WIDGETS-42")

		working := r.provision()
		if len(r.mounted()) != 0 {
			t.Errorf("vwsd mounted %v, want no mount for a branch with no one fork point", r.mounted())
		}
		requireFallback(t, r, working, "fork point not unique: the git cache names ")
		if miss := r.lines()[len(r.lines())-1]; !strings.Contains(miss, side) || !strings.Contains(miss, ahead) {
			t.Errorf("the miss %q does not name both %s and %s", miss, side, ahead)
		}
		r.requireGitCacheOnly()
	})
}

// A virtual provision on a git cache whose sidecar is unavailable checks the issue out from the
// git cache, then GitHub's delta: the whole tree of main, the log line naming the git cache, and
// no route of the repository cache asked.
func TestVirtualFallbackFillsFromTheGitCache(t *testing.T) {
	t.Parallel()
	tree := map[string]string{"alpha.txt": "alpha content\n", "nested/beta.txt": "beta content\n"}
	r := newVirtualRigOnGitCache(t)
	pushTreeFiles(t, r.run.remote, "main", tree)
	r.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "mknod /dev/fuse: operation not permitted")

	working := r.provision()
	requireFallback(t, r, working, "mknod /dev/fuse: operation not permitted")
	requireWholeTree(t, working, tree)
	r.requireGitCacheOnly()
	want := " bytes from the git cache " + r.gitCache.URL + "/acme/widgets in "
	if !slices.ContainsFunc(r.lines(), func(line string) bool { return strings.Contains(line, want) }) {
		t.Errorf("the fallback logged %q, want a line naming the git cache: %q", r.lines(), want)
	}
}

// A git cache asked whether the branch's head is one of the default branch's commits, when
// GitHub's fetch of the branch's own commits selects none (a branch made at main, with none of its
// own), is reported as what it did: it refused the pod's token, with a 403 of its own (it admits
// another token) or with a 401 it passed through from GitHub; it failed (its server is gone); or
// it answered that it lacks the commit (it serves a copy of the repository taken before main
// reached the branch's head). Only the last says the cache "does not hold" the head. In none is a
// fork point mounted. The refusals are the rig's control: the cache's admission is what lets the
// cases above through.
func TestVirtualOnAGitCacheSaysWhyItCouldNotAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, says, never string
		// setup serves the rig's git cache and answers the commit the branch is made at.
		setup func(r *virtualRig) string
	}{
		{"a cache that refuses the token", "the git cache refused the pod's token", "does not hold",
			func(r *virtualRig) string {
				r.gitCache = fixturegit.ServeGitCache(r.t, "ghs_another_token", map[string]string{"acme/widgets": r.run.remote})
				return r.history.git("rev-parse", "HEAD")
			}},
		{"a cache that is gone", "the git cache failed when asked", "does not hold",
			func(r *virtualRig) string {
				r.gitCache = fixturegit.ServeGitCache(r.t, testInstallationToken, map[string]string{"acme/widgets": r.run.remote})
				r.gitCache.Stop()
				return r.history.git("rev-parse", "HEAD")
			}},
		{"a cache that passes GitHub's 401 through", "the git cache refused the pod's token", "does not hold",
			func(r *virtualRig) string {
				r.gitCache = fixturegit.ServeGitCache(r.t, testInstallationToken, map[string]string{"acme/widgets": r.run.remote})
				r.gitCache.Unauthorized.Store(true)
				return r.history.git("rev-parse", "HEAD")
			}},
		{"a cache that lacks the branch's head", "the git cache does not hold the branch's head", "refused",
			func(r *virtualRig) string {
				stale := filepath.Join(r.t.TempDir(), "stale.git")
				r.history.git("clone", "--quiet", "--bare", r.run.remote, stale)
				r.gitCache = fixturegit.ServeGitCache(r.t, testInstallationToken, map[string]string{"acme/widgets": stale})
				head := r.history.write(map[string]*string{"after.txt": new("after the cache's copy\n")}, "after the cache's copy")
				r.history.push("main")
				return head
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			start := tc.setup(r)
			r.history.git("branch", "-f", "legion/WIDGETS-42", start)
			r.history.push("legion/WIDGETS-42")
			r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
			r.history.push("main")

			_, err := r.try()
			if err == nil || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), tc.never) {
				t.Fatalf("ProvisionVirtual = %v, want an error that says %q and not %q", err, tc.says, tc.never)
			}
			if len(r.mounted()) != 0 {
				t.Errorf("vwsd mounted %v on a fork point the cache did not answer", r.mounted())
			}
		})
	}
}

// Each answer the cache gives a reader it refuses is read as the refusal of the pod's token: its
// own 403, for a token GitHub knows and does not admit, and GitHub's 401 passed through, for one
// GitHub does not know. git writes neither alike: the 403 names its status, and the 401 is
// `could not read Username … terminal prompts disabled`, with no status at all. The control is
// the cache serving the same fetch, which is no refusal.
func TestTheRefusalOfEachAnswerTheCacheGives(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		token   string
		passes  bool
		refused bool
	}{
		{"a 403 of the cache's own", "ghs_another_token", false, true},
		{"a 401 passed through from GitHub", testInstallationToken, true, true},
		{"the control, a fetch the cache serves", testInstallationToken, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			r.gitCache = fixturegit.ServeGitCache(t, testInstallationToken, map[string]string{"acme/widgets": r.run.remote})
			r.gitCache.Unauthorized.Store(tc.passes)
			cache := GitCache{URL: r.gitCache.URL + "/acme/widgets", CAFile: r.gitCache.CAFile}
			ctx, run := testwait.Context(t), newLocalRunner(t)
			dir := filepath.Join(t.TempDir(), "history.git")
			if _, err := RunChecked(ctx, run, []string{"git", "init", "--bare", "--quiet", dir}, isolatedGitConfig, filepath.Dir(dir)); err != nil {
				t.Fatal(err)
			}
			err := fetchFromGitCache(ctx, run, cache, staticToken(tc.token), dir, CommandTimeout, nil, "+refs/heads/main:refs/heads/main")
			refused := errors.As(err, new(*cacheRefusal))
			switch {
			case !tc.refused:
				if err != nil {
					t.Errorf("the control's fetch = %v, want the cache to serve it", err)
				}
			case err == nil || !refused:
				t.Errorf("the fetch = %v (a refusal: %v), want the cache's refusal of the token", err, refused)
			}
		})
	}
}

// virtualOriginAtLocalRemote is a virtual rig's runner whose every fetch and ls-remote reaches each
// of urls at the rig's local bare remote (reachLocalRemote).
type virtualOriginAtLocalRemote struct {
	*k6Runner
	urls []string
}

func (r virtualOriginAtLocalRemote) Run(ctx context.Context, command Command) (Result, error) {
	return r.k6Runner.Run(ctx, reachLocalRemote(command, r.remote, r.urls))
}

// Step commit-history fetches through the provision's own remote (GitOrigin), as every other
// fetch of the provision does, and names no remote of its own: a pod whose origin is the git cache
// sends that fetch to the cache. Here the pod reads the rig's git cache and its origin is the
// cache's base URL. Every fetch of that URL reaches the rig's remote at the local bare remote, as a
// fetch of GitHub's does (recordingRunner), since the fixture cache admits no credential the
// provision's GitHub-scoped helper gives. So a step that named GitHub's URL would fetch too, and
// the test reads where the step's fetch was sent. The default branch has commits behind the
// depth-one fetch, so the step has a history to complete.
func TestTheCommitHistoryFetchGoesToTheProvisionsOrigin(t *testing.T) {
	t.Parallel()
	r := newVirtualRigOnGitCache(t)
	r.history.git("--git-dir="+r.run.remote, "config", "uploadpack.allowFilter", "true")
	r.history.write(map[string]*string{"m1.txt": new("m1\n")}, "m1")
	r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
	r.history.push("main")
	r.request.Origin = GitOrigin{Base: r.gitCache.URL}
	origin := r.request.Origin.URL(r.request.Repo)

	working, err := r.tryWith(virtualOriginAtLocalRemote{k6Runner: r.run, urls: []string{origin}})
	if err != nil {
		t.Fatalf("ProvisionVirtual: %v\nit logged:\n%s", err, strings.Join(r.lines(), "\n"))
	}
	var sent [][]string
	for _, call := range r.run.Calls() {
		if slices.Contains(call.Argv, "--unshallow") {
			sent = append(sent, call.Argv)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("the provision made %d commit-history fetches, want 1: %q", len(sent), sent)
	}
	if !slices.Contains(sent[0], origin) || slices.Contains(sent[0], GitHubURL(r.request.Repo)) {
		t.Errorf("the commit-history fetch was sent as %q, want it sent to the provision's origin %s and not to GitHub", sent[0], origin)
	}
	if _, err := os.Lstat(filepath.Join(working.Clone, ".git", "shallow")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the clone still has a .git/shallow (%v), want the fetch to have completed its history", err)
	}
}
