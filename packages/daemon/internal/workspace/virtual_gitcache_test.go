package workspace

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwstest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient/vwsv1"
)

func (r *virtualRig) requireGitCacheOnly() {
	r.t.Helper()
	r.gitCache.Admitted(r.t, "/acme/widgets/")
	for _, request := range r.gitCache.Requests() {
		if base := path.Base(request.Path); base == "independent" || base == "healthz" || base == "tar" || base == "packs" {
			r.t.Errorf("the git cache was asked the repository cache's %s", request.Path)
		}
	}
}

func TestVirtualFallbackFillsFromTheGitCache(t *testing.T) {
	t.Parallel()
	tree := map[string]string{"alpha.txt": "alpha content\n", "nested/beta.txt": "beta content\n"}
	r := newVirtualRig(t)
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

func TestVirtualOnAGitCacheSaysWhyItCouldNotAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, says, never string
		setup             func(r *virtualRig) string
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
	t.Run("a 403 that repeats the credential", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, password, _ := r.BasicAuth()
			http.Error(w, "refused "+password+", sent as Authorization: "+r.Header.Get("Authorization"), http.StatusForbidden)
		}))
		t.Cleanup(server.Close)
		ca := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, run := testwait.Context(t), newLocalRunner(t)
		dir := filepath.Join(t.TempDir(), "history.git")
		if _, err := RunChecked(ctx, run, []string{"git", "init", "--bare", "--quiet", dir}, isolatedGitConfig, filepath.Dir(dir)); err != nil {
			t.Fatal(err)
		}
		err := fetchFromGitCache(ctx, run, GitCache{URL: server.URL + "/acme/widgets", CAFile: ca}, staticToken(testInstallationToken), dir, CommandTimeout, nil, "+refs/heads/main:refs/heads/main")
		if !errors.As(err, new(*cacheRefusal)) {
			t.Errorf("the fetch = %v, want the cache's refusal of the token", err)
		}
		said := fmt.Sprint(err)
		if strings.Contains(said, testInstallationToken) || strings.Contains(said, basicCredential(testInstallationToken)) {
			t.Errorf("the refusal carries the credential: %s", said)
		}
		for _, want := range []string{"remote: refused ***, sent as Authorization: Basic ***", "The requested URL returned error: 403"} {
			if !strings.Contains(said, want) {
				t.Errorf("the refusal = %s, want what the cache said: %q", said, want)
			}
		}
	})
}

type virtualOriginAtLocalRemote struct {
	*k6Runner
	urls []string
}

func (r virtualOriginAtLocalRemote) Run(ctx context.Context, command Command) (Result, error) {
	return r.k6Runner.Run(ctx, reachLocalRemote(command, r.remote, r.urls))
}

func TestTheCommitHistoryFetchGoesToTheProvisionsOrigin(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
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
