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

//go:embed gitcache.gitconfig
var gitCacheConfig string

type GitCache struct {
	URL          string
	CAFile       string
	Token        string
	Unauthorized atomic.Bool

	server   *httptest.Server
	mu       sync.Mutex
	requests []GitCacheRequest
}

type GitCacheRequest struct {
	Path, Authorization string
}

func ServeGitCache(tb testing.TB, token string, repositories map[string]string) *GitCache {
	tb.Helper()
	return serveGitCache(tb, token, repositories, gitCacheConfig)
}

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

func (c *GitCache) Requests() []GitCacheRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

func (c *GitCache) Stop() {
	c.server.Close()
}

func (c *GitCache) Basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+c.Token))
}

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
