//go:build actorjobs

package actorjobs

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

const (
	githubOwner = "acme"
	githubRepo  = "widgets"
)

type githubFake struct {
	t        *testing.T
	proxyURL string
	repo     *githubtest.GitRepo
	mu       sync.Mutex
	requests []string
}

func startGitHub(t *testing.T, dir string, ca *testCA) *githubFake {
	t.Helper()
	g := &githubFake{t: t, repo: githubtest.GitRepository(t, githubOwner, githubRepo, "main")}
	gitRoot := filepath.Join(dir, "git")
	if err := os.MkdirAll(filepath.Join(gitRoot, githubOwner), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{githubRepo, githubRepo + ".git"} {
		if err := os.Symlink(g.repo.Dir(), filepath.Join(gitRoot, githubOwner, name)); err != nil {
			t.Fatal(err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.Host+r.URL.RequestURI())
		g.mu.Unlock()
		if r.Host == "github.com" {
			backend.ServeHTTP(w, r)
			return
		}
		if g.repo.Handler(w, r) {
			return
		}
		g.api(w, r)
	}))
	server.TLS = ca.serverConfig("api.github.com", "github.com")
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "the actorjobs proxy reaches the fixture GitHub alone", http.StatusBadGateway)
			return
		}
		relayConnect(w, server.Listener.Addr().String())
	}))
	t.Cleanup(proxy.Close)
	g.proxyURL = proxy.URL
	return g
}

func (g *githubFake) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	prefix := "/repos/" + githubOwner + "/" + githubRepo
	full := githubOwner + "/" + githubRepo
	switch path := r.URL.Path; {
	case path == "/graphql":
		role := "implement"
		if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
			role = "review"
		}
		fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
	case path == "/apps/legion-implement":
		fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
	case path == "/apps/legion-review":
		fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
	case path == "/users/legion-implement[bot]" || path == "/users/legion-review[bot]":
		fmt.Fprint(w, `{"id":42}`)
	case path == "/installation/repositories":
		fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, full)
	case strings.HasPrefix(path, prefix+"/branches/"):
		head := g.repo.Head(g.t, strings.TrimPrefix(path, prefix+"/branches/"))
		fmt.Fprintf(w, `{"name":%q,"commit":{"sha":%q}}`, strings.TrimPrefix(path, prefix+"/branches/"), head)
	case strings.HasPrefix(path, prefix+"/contents/"):
		g.contents(w, strings.TrimPrefix(path, prefix+"/contents/"), r.URL.Query().Get("ref"))
	case path == "/rate_limit":
		fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"message":"Not Found","documentation_url":"the actorjobs GitHub fake does not serve %s"}`, path)
	}
}

func (g *githubFake) contents(w http.ResponseWriter, file, ref string) {
	if ref == "" {
		ref = "main"
	}
	cmd := exec.Command("git", "--git-dir", g.repo.Dir(), "show", ref+":"+file)
	cmd.Env = append(hostEnv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "HOME="+filepath.Dir(g.repo.Dir()))
	body, err := cmd.Output()
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "name": filepath.Base(file), "path": file, "encoding": "base64",
		"size": len(body), "content": base64.StdEncoding.EncodeToString(body)})
}

func (g *githubFake) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.requests...)
}

func relayConnect(w http.ResponseWriter, upstream string) {
	backend, err := net.DialTimeout("tcp", upstream, 5*time.Second)
	if err != nil {
		http.Error(w, "the upstream did not answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		backend.Close()
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		backend.Close()
		return
	}
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	if buffered.Reader.Buffered() > 0 {
		pending, _ := buffered.Reader.Peek(buffered.Reader.Buffered())
		_, _ = backend.Write(pending)
	}
	go func() { _, _ = io.Copy(backend, client); backend.Close() }()
	go func() { _, _ = io.Copy(client, backend); client.Close() }()
}
