package workspace

import (
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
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

// A git cache that does not admit the pod's token (here: it admits another) refuses each of its
// reads, so a provision that must ask it fails on the cache's 403 rather than mounting a fork
// point it could not check. It is the control of the rig: the cache's admission is what lets the
// cases above through.
func TestVirtualOnAGitCacheThatRefusesTheToken(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	r.gitCache = fixturegit.ServeGitCache(t, "ghs_another_token", map[string]string{"acme/widgets": r.run.remote})
	start := r.history.git("rev-parse", "HEAD")
	r.history.git("branch", "legion/WIDGETS-42", start)
	r.history.push("legion/WIDGETS-42")
	r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
	r.history.push("main")

	_, err := r.try()
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("ProvisionVirtual on a cache that refuses the token = %v, want the cache's 403", err)
	}
	if len(r.mounted()) != 0 {
		t.Errorf("vwsd mounted %v on a fork point the cache did not answer", r.mounted())
	}
}
