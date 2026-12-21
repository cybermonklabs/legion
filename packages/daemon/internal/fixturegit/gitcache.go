package fixturegit

import (
	_ "embed"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// gitCacheConfig is the git cache's settings that decide what its upload-pack serves a reader,
// which GitCache's http-backend reads as its system configuration: a copy of lattice's, pinned and
// held to its source by TestTheGitCacheFixtureServesTheCachesUploadPackSettings.
//
//go:embed gitcache.gitconfig
var gitCacheConfig string

// GitCache is the git cache (INFRA-4651) as its design admits readers: a real git http-backend
// over TLS at 127.0.0.1, whose certificate CAFile trusts, serving each bare repository it was made
// with at URL/<owner>/<name> with the cache's own upload-pack settings (gitCacheConfig), so a
// filter the cache refuses is refused here too. A request with no Authorization gets 401 and
// WWW-Authenticate: Basic; one with HTTP Basic auth of x-access-token and Token is served; every
// other, a Bearer token among them, gets 403. Unauthorized makes every request a 401, as the
// cache answers one it passes through from GitHub for a token GitHub does not know. It records
// each request's path and Authorization.
type GitCache struct {
	// URL is the cache's base, https://127.0.0.1:<port>, under which <owner>/<name> is a
	// repository.
	URL    string
	CAFile string
	Token  string
	// Unauthorized answers every request with 401 and WWW-Authenticate: Basic, whatever it
	// carries.
	Unauthorized atomic.Bool

	server   *httptest.Server
	mu       sync.Mutex
	requests []GitCacheRequest
}

// GitCacheRequest is one request the cache read: its path and its Authorization header, "" for
// none.
type GitCacheRequest struct {
	Path, Authorization string
}

// ServeGitCache is a GitCache that admits token, serving each bare repository of repositories at
// its <owner>/<name>. It runs the git first on the test process's PATH as its http-backend, and
// stops when the test ends.
func ServeGitCache(tb testing.TB, token string, repositories map[string]string) *GitCache {
	tb.Helper()
	return serveGitCache(tb, token, repositories, gitCacheConfig)
}

// serveGitCache is ServeGitCache with system as the http-backend's system configuration.
func serveGitCache(tb testing.TB, token string, repositories map[string]string, system string) *GitCache {
	tb.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		tb.Fatalf("the git cache runs a real git http-backend: %v", err)
	}
	root, home := tb.TempDir(), tb.TempDir()
	for name, bare := range repositories {
		served := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(served), 0o700); err != nil {
			tb.Fatal(err)
		}
		if err := os.Symlink(bare, served); err != nil {
			tb.Fatal(err)
		}
	}
	config := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(config, []byte(system), 0o600); err != nil {
		tb.Fatal(err)
	}
	c := &GitCache{Token: token}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_SYSTEM=" + config, "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + home,
	}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		c.mu.Lock()
		c.requests = append(c.requests, GitCacheRequest{Path: r.URL.Path, Authorization: header})
		c.mu.Unlock()
		user, password, ok := r.BasicAuth()
		switch {
		case header == "" || c.Unauthorized.Load():
			w.Header().Set("WWW-Authenticate", `Basic realm="git-cache"`)
			http.Error(w, "a credential is required", http.StatusUnauthorized)
		case !ok || user != "x-access-token" || password != c.Token:
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			backend.ServeHTTP(w, r)
		}
	}))
	tb.Cleanup(server.Close)
	c.URL, c.server = server.URL, server
	c.CAFile = filepath.Join(tb.TempDir(), "git-cache-ca.pem")
	if err := os.WriteFile(c.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		tb.Fatal(err)
	}
	return c
}

// Requests is every request the cache read, in order.
func (c *GitCache) Requests() []GitCacheRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Stop stops the cache before the test ends, so every later request finds no server at URL.
func (c *GitCache) Stop() {
	c.server.Close()
}

// Basic is the Authorization the cache admits: HTTP Basic of x-access-token and Token.
func (c *GitCache) Basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+c.Token))
}

// Admitted fails the test unless the cache read at least one request under prefix and each such
// request carried Basic.
func (c *GitCache) Admitted(tb testing.TB, prefix string) {
	tb.Helper()
	var under []GitCacheRequest
	for _, request := range c.Requests() {
		if strings.HasPrefix(request.Path, prefix) {
			under = append(under, request)
		}
	}
	if len(under) == 0 || slices.ContainsFunc(under, func(r GitCacheRequest) bool { return r.Authorization != c.Basic() }) {
		tb.Errorf("the git cache read %+v under %s, want at least one request, each with Basic x-access-token", under, prefix)
	}
}
