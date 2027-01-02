//go:build actorjobs

package actorjobs

import (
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
)

const (
	githubOwner = "acme"
	githubRepo  = "widgets"
)

type githubFake struct {
	t        *testing.T
	proxyURL string
	gitRoot  string
	head     string
	mu       sync.Mutex
	requests []string
}

func startGitHub(t *testing.T, dir string, ca *testCA) *githubFake {
	t.Helper()
	g := &githubFake{t: t, gitRoot: filepath.Join(dir, "git")}
	g.head = g.seed(dir)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + g.gitRoot, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.Host+r.URL.Path)
		g.mu.Unlock()
		if r.Host == "github.com" {
			backend.ServeHTTP(w, r)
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

func (g *githubFake) seed(dir string) string {
	g.t.Helper()
	work := filepath.Join(dir, "git-seed")
	bare := filepath.Join(g.gitRoot, githubOwner, githubRepo)
	env := append(hostEnv("PATH"), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=actorjobs", "GIT_AUTHOR_EMAIL=actorjobs@example.test",
		"GIT_COMMITTER_NAME=actorjobs", "GIT_COMMITTER_EMAIL=actorjobs@example.test")
	run := func(cwd string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = cwd, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			g.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, d := range []string{work, filepath.Dir(bare)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			g.t.Fatal(err)
		}
	}
	run(work, "init", "-q", "-b", "main")
	writeFile(g.t, filepath.Join(work, "README.md"), "actorjobs fixture\n")
	run(work, "add", "README.md")
	run(work, "commit", "-q", "-m", "seed")
	run(dir, "clone", "-q", "--bare", work, bare)
	return run(work, "rev-parse", "HEAD")
}

func (g *githubFake) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	full := githubOwner + "/" + githubRepo
	switch r.URL.Path {
	case "/graphql":
		role := "implement"
		if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
			role = "review"
		}
		fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
	case "/apps/legion-implement":
		fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
	case "/apps/legion-review":
		fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
	case "/users/legion-implement[bot]", "/users/legion-review[bot]":
		fmt.Fprint(w, `{"id":42}`)
	case "/installation/repositories":
		fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, full)
	case "/repos/" + full:
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","private":true}`, full)
	case "/repos/" + full + "/git/ref/heads/main", "/repos/" + full + "/branches/main":
		fmt.Fprintf(w, `{"object":{"sha":%q},"commit":{"sha":%q}}`, g.head, g.head)
	case "/repos/" + full + "/git/refs":
		var ref struct{ Ref, SHA string }
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&ref) != nil || !strings.HasPrefix(ref.Ref, "refs/heads/") {
			http.Error(w, "expected a branch", http.StatusBadRequest)
			return
		}
		cmd := exec.Command("git", "update-ref", ref.Ref, ref.SHA)
		cmd.Dir = filepath.Join(g.gitRoot, githubOwner, githubRepo)
		if out, err := cmd.CombinedOutput(); err != nil {
			http.Error(w, fmt.Sprintf("create the branch: %v: %s", err, out), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, ref.Ref, ref.SHA)
	case "/rate_limit":
		fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
	default:
		http.Error(w, "the fixture GitHub does not serve "+r.URL.Path, http.StatusNotFound)
	}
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
