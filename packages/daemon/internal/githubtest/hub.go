package githubtest

import (
	"crypto/rsa"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// HubApp configures a GitHub App. The Hub generates an RSA key when Key is nil.
type HubApp struct {
	Slug string
	ID   int64
	Key  *rsa.PrivateKey
}

// HubSpec configures the Apps, owner-to-installation IDs, and webhook destination.
// CI enables delivery of CI webhooks. The CI read routes work with either setting.
type HubSpec struct {
	Apps                      []HubApp
	Installations             map[string]int64
	WebhookURL, WebhookSecret string
	CI                        bool
}

// RepoOption configures a repository served by the Hub.
type RepoOption func(*hubRepository)

// WithRequiredChecks sets the required check names on the default branch.
// Repositories require gate by default. An empty list leaves the branch unprotected.
func WithRequiredChecks(names ...string) RepoOption {
	return func(repo *hubRepository) { repo.required = slices.Clone(names) }
}

// HubRequest records a request to the fake with its response status and credential identity.
type HubRequest struct {
	At                        time.Time
	Method, Host, Path, Query string
	Status                    int
	Actor, TokenKind          string
}

// Hub serves git and GitHub APIs on their normal hostnames through a loopback proxy.
type Hub struct {
	t                                         testing.TB
	root, git, proxyURL, caFile, emptyCertDir string
	spec                                      HubSpec
	apps                                      map[string]HubApp
	keys                                      map[string]string

	mu                 sync.Mutex
	repos              map[string]*hubRepository
	tokens             map[string]hubCredential
	nextID             int64
	requests, unserved []HubRequest
	webhookCond        *sync.Cond
	pending            []hubPendingDelivery
	sending            bool
	deliveries         []HubDelivery
	closed             bool
	rateWindow         time.Time
	rateUsed           map[string]int

	guardMu     sync.Mutex
	allow       []string
	real, other []GuardAttempt
	rejected    []RejectedHandshake
	tunnels     map[net.Conn]struct{}
	guardClosed bool
}

type hubRepository struct {
	*GitRepo
	required                  []string
	ci                        []hubCI
	activity                  []map[string]any
	reviews, comments, events map[int][]map[string]any
}

// NewHub starts the local GitHub fake and registers shutdown and the guard check with t.
func NewHub(t testing.TB, spec HubSpec) *Hub {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	installations := make(map[string]int64, len(spec.Installations))
	for owner, id := range spec.Installations {
		installations[strings.ToLower(owner)] = id
	}
	spec.Installations = installations
	h := &Hub{t: t, root: t.TempDir(), git: git, spec: spec, repos: map[string]*hubRepository{},
		apps: map[string]HubApp{}, keys: map[string]string{}, tokens: map[string]hubCredential{}, tunnels: map[net.Conn]struct{}{}}
	h.setupApps(spec.Apps)
	h.webhookCond = sync.NewCond(&h.mu)
	finished := make(chan struct{})
	go func() { defer close(finished); h.sendWebhooks() }()
	t.Cleanup(func() {
		h.mu.Lock()
		h.closed = true
		h.webhookCond.Signal()
		h.mu.Unlock()
		<-finished
	})
	t.Cleanup(func() { h.RequireNoRealGitHub(t) })
	h.startGuard()
	return h
}

// Repository creates and serves a bare git repository initialized on defaultBranch.
// Repeated calls with the same owner and name return that repository.
func (h *Hub) Repository(owner, name, defaultBranch string, opts ...RepoOption) *GitRepo {
	h.t.Helper()
	if !hubRepositoryPart(owner) || !hubRepositoryPart(name) || strings.HasSuffix(name, ".git") {
		h.t.Fatalf("invalid GitHub repository %q/%q", owner, name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strings.ToLower(owner + "/" + name)
	if repo := h.repos[key]; repo != nil {
		return repo.GitRepo
	}
	root, err := os.MkdirTemp(h.root, "repo-")
	if err != nil {
		h.t.Fatal(err)
	}
	g := newGitRepository(h.t, root, owner, name, defaultBranch)
	g.t = nil
	g.Identify(h.id())
	if _, err := g.git("config", "http.receivepack", "true"); err != nil {
		h.t.Fatal(err)
	}
	repo := &hubRepository{GitRepo: g, required: []string{"gate"}, reviews: map[int][]map[string]any{},
		comments: map[int][]map[string]any{}, events: map[int][]map[string]any{}}
	for _, apply := range opts {
		apply(repo)
	}
	h.repos[key] = repo
	return g
}

func hubRepositoryPart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

func (h *Hub) id() int64 {
	h.nextID++
	return h.nextID
}

// SetWebhook sets the destination and signing secret for subsequent events.
// Pass an empty URL to stop queuing deliveries.
func (h *Hub) SetWebhook(url, secret string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.spec.WebhookURL, h.spec.WebhookSecret = url, secret
}

// Requests returns the fake's completed requests, including refusals and unknown routes.
func (h *Hub) Requests() []HubRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests)
}

// Unserved returns the requests with an unimplemented route or GraphQL operation.
func (h *Hub) Unserved() []HubRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.unserved)
}

type hubResponse struct {
	http.ResponseWriter
	status int
}

func (w *hubResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *hubResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *hubResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (h *Hub) serve(writer http.ResponseWriter, r *http.Request) {
	at := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	w := &hubResponse{ResponseWriter: writer}
	auth := h.credential(r, at)
	host := hubHost(r.Host)
	handled := false
	switch host {
	case "github.com":
		handled = h.serveGit(w, r, auth)
	case "api.github.com":
		w.Header().Set("Content-Type", "application/json")
		h.rateHeaders(w.Header(), r, auth, at)
		handled = h.serveAPI(w, r, auth)
	}
	if w.status == 0 {
		hubMessage(w, http.StatusNotFound, "Not Found")
	}
	request := HubRequest{At: at, Host: host, Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Status: w.status, Actor: auth.actor, TokenKind: auth.kind}
	h.requests = append(h.requests, request)
	if !handled {
		h.unserved = append(h.unserved, request)
	}
}

func (h *Hub) serveAPI(w http.ResponseWriter, r *http.Request, auth hubCredential) bool {
	if r.URL.Path == "/graphql" && r.Method == http.MethodPost {
		return h.graphQL(w, r, auth)
	}
	if h.serveAuth(w, r, auth) {
		return true
	}
	owner, tail, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	if !ok || !strings.HasPrefix(r.URL.Path, "/repos/") {
		return false
	}
	name, route, _ := strings.Cut(tail, "/")
	repo := h.repos[strings.ToLower(owner+"/"+name)]
	if repo == nil {
		return false
	}
	return h.serveRepository(w, r, repo, route, auth)
}

func (h *Hub) serveGit(w http.ResponseWriter, r *http.Request, auth hubCredential) bool {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) != 3 {
		return false
	}
	repo := h.repos[strings.ToLower(parts[0]+"/"+strings.TrimSuffix(parts[1], ".git"))]
	if repo == nil {
		return false
	}
	path := parts[2]
	push := r.Method == http.MethodPost && path == "git-receive-pack"
	if !push && !(r.Method == http.MethodPost && path == "git-upload-pack") && !(r.Method == http.MethodGet && path == "info/refs") {
		return false
	}
	if (len(h.apps) > 0 && auth.kind == "anonymous") || auth.kind == "invalid" {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		hubMessage(w, http.StatusUnauthorized, "Bad credentials")
		return true
	}
	if !auth.allows(repo) {
		hubMessage(w, http.StatusForbidden, "Resource not accessible by integration")
		return true
	}
	backend := cgi.Handler{Path: h.git, Args: []string{"http-backend"}, Env: append(slices.Clone(repo.env),
		"GIT_PROJECT_ROOT="+filepath.Dir(repo.dir), "GIT_HTTP_EXPORT_ALL=1")}
	request := r.Clone(r.Context())
	request.URL.Path = "/" + filepath.Base(repo.dir) + "/" + path
	request.URL.RawPath = ""
	// net/http/cgi requires a content length. Git uses chunked encoding for packs larger than http.postBuffer.
	if r.ContentLength < 0 {
		pack, err := os.CreateTemp(h.root, "git-pack-")
		if err != nil {
			hubMessage(w, http.StatusInternalServerError, err.Error())
			return true
		}
		defer os.Remove(pack.Name())
		defer pack.Close()
		length, err := io.Copy(pack, r.Body)
		if err != nil {
			hubMessage(w, http.StatusBadRequest, "Cannot read git request body")
			return true
		}
		if _, err := pack.Seek(0, io.SeekStart); err != nil {
			hubMessage(w, http.StatusInternalServerError, err.Error())
			return true
		}
		request.ContentLength, request.Body, request.TransferEncoding = length, pack, nil
	}
	if push {
		repo.mu.Lock()
		defer repo.mu.Unlock()
		before := repo.heads()
		backend.ServeHTTP(w, request)
		h.refChanges(repo, before, auth.actor, "")
	} else {
		backend.ServeHTTP(w, request)
	}
	return true
}

func hubJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func hubMessage(w http.ResponseWriter, status int, message string) {
	hubJSON(w, status, map[string]string{"message": message})
}

func hubWriteFile(t testing.TB, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
