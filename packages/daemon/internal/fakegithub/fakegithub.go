// Package fakegithub is GitHub as a test meets it: git's smart HTTP, served by a real git
// http-backend (upload-pack and receive-pack), and the REST and GraphQL calls the daemon, its
// pods and the leak guard make (api.go), over TLS with a certificate for github.com and
// api.github.com that an authority of the server's own signed, and, where Options.PlainHTTP asks,
// over plain HTTP on a second listener too (PlainAddr). A test reaches it as GitHub itself: a
// process the test starts through Route's CONNECT proxy and trust file, an in-process client
// through Client, and a kind cluster's pods through a DNS rule that sends both names to the
// server's listeners (internal/kindtest), the plain one for a process that trusts no authority of
// the test's, under a deployment's github_url of http://github.com.
//
// What it holds is the test's: the repositories it serves (Serve, NewRepository), the tokens it
// takes (Grant) and the Apps that mint them (AddApp), the pull requests, reviews, collaborator
// permissions and branch activity it answers (AddPullRequest, AddReview, SetPermission,
// AddActivity), and the webhook its push and pull request events go to, signed as GitHub signs
// them (Webhooks, webhook.go). What it refuses is what GitHub refuses: a git request with no
// credential, or one GitHub does not take, answers 401 with GitHub's Basic challenge, but a read
// of a public repository with none; a push with a token that may not write answers 403; a REST
// call on a private repository the caller's token does not reach answers 404, a write among them;
// and a REST write on a public repository answers 403 to a token that may not write, or whose
// installation does not reach the repository.
package fakegithub

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// The names GitHub serves under, both of which the server's certificate carries: git's smart HTTP
// on github.com, and the REST and GraphQL APIs on api.github.com.
const (
	Host    = "github.com"
	APIHost = "api.github.com"
	// API is GitHub's REST root as the daemon names it (githubrest.RepositoryAPI, appauth.New's
	// default base).
	API = "https://" + APIHost
	// GrantedLogin is the account a token of Grant's acts as, which GraphQL's viewer names.
	GrantedLogin = "legion-test-user"
)

// Options is how Start serves.
type Options struct {
	// Listen is the address the server listens on; empty is 127.0.0.1:0. A kind rig's is its
	// network's gateway, which the cluster's pods reach (internal/kindtest).
	Listen string
	// PlainHTTP also serves the same handler, every route of git's smart HTTP and of the REST and
	// GraphQL APIs, over plain HTTP/1.1, on a listener of its own at Listen's host and a port of
	// its own (PlainAddr): what a process that reaches GitHub at a github_url of
	// http://github.com, and trusts no authority of the test's, reaches. Its requests are
	// answered and logged (Requests) as the TLS listener's are.
	PlainHTTP bool
}

// Server is one fake GitHub, closed when the test that started it ends.
type Server struct {
	git  string
	root string
	addr string
	// plainAddr is the plain-HTTP listener's host:port (Options.PlainHTTP), "" where it serves
	// none.
	plainAddr string
	ca        *x509.Certificate
	caPEM     []byte
	caFile    string
	backend   *cgi.Handler
	// home is the home every git the server runs itself reads (fixtureenv.Isolated): empty, and
	// the server's own.
	home string

	mu       sync.Mutex
	ids      int64
	repos    map[string]*repository
	tokens   map[string]*grant
	apps     map[int64]*app
	requests []string
	// hook is where the server delivers its events (Webhooks), nil for none, and delivered what
	// came of each delivery made.
	hook      *webhook
	delivered []string
	// hooks is every hook goroutine Webhooks started, hooksContext what cancels their deliveries
	// and stopHooks its cancel, which the test's end calls (stopWebhooks).
	hooks        sync.WaitGroup
	hooksContext context.Context
	stopHooks    context.CancelFunc
	// tokenLifetime is how long an installation token lives (SetTokenLifetime); zero is an hour.
	tokenLifetime time.Duration
}

// Repository is one repository the server serves: its owner and name as GitHub spells them, the
// bare repository git serves it from, and whether GitHub shows it to anyone (public) or only to a
// token that reaches it.
type Repository struct {
	Owner, Name string
	Bare        string
	Public      bool
}

// Slug is the repository's owner/name.
func (r Repository) Slug() string { return r.Owner + "/" + r.Name }

// URL is the repository's clone URL, as workspace.GitHubBase.RepositoryURL writes one.
func (r Repository) URL() string { return "https://" + Host + "/" + r.Slug() }

// Start serves a fake GitHub over TLS on options.Listen until the test ends, and over plain HTTP
// too where options.PlainHTTP asks.
func Start(t testing.TB, options Options) *Server {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the fake GitHub serves git through a real git http-backend: %v", err)
	}
	listener, err := net.Listen("tcp", cmp.Or(options.Listen, "127.0.0.1:0"))
	if err != nil {
		t.Fatalf("the fake GitHub cannot listen on %s: %v", cmp.Or(options.Listen, "127.0.0.1:0"), err)
	}
	s := &Server{
		git: git, root: t.TempDir(), home: t.TempDir(), addr: listener.Addr().String(),
		repos: map[string]*repository{}, tokens: map[string]*grant{}, apps: map[int64]*app{},
	}
	s.hooksContext, s.stopHooks = context.WithCancel(context.Background())
	t.Cleanup(s.stopWebhooks)
	// http.receivepack serves a push, which git http-backend otherwise serves only to a request
	// whose REMOTE_USER is set, and Go's CGI host sets none: the server decides who may push
	// before the backend runs. No configuration of the machine's is read.
	s.backend = &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + s.root, "GIT_HTTP_EXPORT_ALL=1",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true",
	}}
	authority := NewAuthority(t, "fake GitHub test authority")
	s.ca = authority.Certificate
	s.caPEM = authority.PEM()
	s.caFile = filepath.Join(t.TempDir(), "fake-github-ca.pem")
	if err := os.WriteFile(s.caFile, s.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	_ = server.Listener.Close()
	server.Listener = listener
	server.TLS = &tls.Config{Certificates: []tls.Certificate{authority.Leaf(t, Host, APIHost)}}
	server.StartTLS()
	// Registered after stopWebhooks, so it runs first: the server stops taking requests, and so
	// queueing events, before the hooks are stopped.
	t.Cleanup(server.Close)
	if options.PlainHTTP {
		host, _, err := net.SplitHostPort(s.addr)
		if err != nil {
			t.Fatal(err)
		}
		plainListener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Fatalf("the fake GitHub cannot listen for plain HTTP on %s: %v", host, err)
		}
		plain := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
		_ = plain.Listener.Close()
		plain.Listener = plainListener
		plain.Start()
		s.plainAddr = plainListener.Addr().String()
		t.Cleanup(plain.Close)
	}
	return s
}

// Addr is the TLS listener's host:port. Its certificate names github.com and api.github.com and
// never this address, so a client reaches it under those names (Client, Route).
func (s *Server) Addr() string { return s.addr }

// PlainAddr is the plain-HTTP listener's host:port (Options.PlainHTTP), "" where Start was asked
// for none.
func (s *Server) PlainAddr() string { return s.plainAddr }

// CAPEM is the server's authority, PEM: what a trust store adds to take its certificate.
func (s *Server) CAPEM() []byte { return slices.Clone(s.caPEM) }

// CAFile is a file holding CAPEM.
func (s *Server) CAFile() string { return s.caFile }

// Client is an HTTP client of this test process that reaches the server under any name and
// trusts its authority alone, so https://github.com and https://api.github.com are the server.
func (s *Server) Client() *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(s.ca)
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, s.addr)
		},
	}}
}

// Route has every git this test starts reach the server as GitHub: https_proxy names a CONNECT
// proxy that tunnels any host to it, GIT_SSL_CAINFO trusts its authority, and no_proxy and
// NO_PROXY are emptied so no host goes around the proxy. It sets the test process's own
// environment (t.Setenv), which a child process inherits.
func (s *Server) Route(t testing.TB) {
	t.Helper()
	t.Setenv("GIT_SSL_CAINFO", s.caFile)
	t.Setenv("https_proxy", "http://"+connectProxy(t, s.addr))
	t.Setenv("no_proxy", "")
	t.Setenv("NO_PROXY", "")
}

// Serve has the server serve repo, from its bare repository, as GitHub serves repo.Slug().
func (s *Server) Serve(t testing.TB, repo Repository) {
	t.Helper()
	owner := filepath.Join(s.root, repo.Owner)
	if err := os.MkdirAll(owner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo.Bare, filepath.Join(owner, repo.Name+".git")); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repos[key(repo.Owner, repo.Name)] = &repository{
		Repository: repo, id: s.nextID(),
		reviews: map[int][]Review{}, permissions: map[string]string{}, activity: map[string][]Activity{},
	}
}

// NewRepository is a repository of its own, served: a bare repository whose default branch, main,
// holds one commit with a README.md, made with git alone and reading no configuration of the
// machine's.
func (s *Server) NewRepository(t testing.TB, owner, name string, public bool) Repository {
	t.Helper()
	repo := Repository{Owner: owner, Name: name, Bare: filepath.Join(t.TempDir(), name+".git"), Public: public}
	run := func(stdin string, args ...string) string {
		t.Helper()
		out, err := s.gitOutput(repo.Bare, stdin, args...)
		if err != nil {
			t.Fatalf("seed %s: %v", repo.Slug(), err)
		}
		return out
	}
	if _, err := s.gitOutput("", "", fixturegit.InitBare(repo.Bare, "main")[1:]...); err != nil {
		t.Fatalf("seed %s: %v", repo.Slug(), err)
	}
	blob := run("# "+name+"\n", "hash-object", "-w", "--stdin")
	tree := run("100644 blob "+blob+"\tREADME.md\n", "mktree")
	commit := run("", "commit-tree", tree, "-m", "The repository's first commit")
	run("", "update-ref", "refs/heads/main", commit)
	s.Serve(t, repo)
	return repo
}

// Grant has the server take token, for every repository, as an account of its own
// (GrantedLogin): one that may push and write refs when write is true, and one that only reads
// otherwise.
func (s *Server) Grant(token string, write bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[token] = &grant{write: write, login: GrantedLogin}
}

// Requests is every request the server answered, one line each: its method, host, path and query,
// and the status it got. No credential is in it.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// grant is what a token the server takes may do: write, the account it acts as, and for an
// installation's token the owner whose repositories it reaches and when it expires.
type grant struct {
	write bool
	login string
	// owner is the account of the installation that minted the token; empty for a token of
	// Grant's, which reaches every repository.
	owner        string
	installation int64
	expires      time.Time
}

// reaches says whether the token reaches repo.
func (g *grant) reaches(repo *repository) bool {
	return g.owner == "" || strings.EqualFold(g.owner, repo.Owner)
}

// live says whether GitHub still takes the token.
func (g *grant) live() bool { return g.expires.IsZero() || time.Now().Before(g.expires) }

// repository is a served repository and what the REST API answers about it.
type repository struct {
	Repository
	id          int64
	pulls       []*PullRequest
	reviews     map[int][]Review
	permissions map[string]string
	activity    map[string][]Activity
}

func key(owner, name string) string { return strings.ToLower(owner + "/" + name) }

// nextID is a fresh id for a repository, an installation, a review or an App; s.mu is held.
func (s *Server) nextID() int64 {
	s.ids++
	return 1000 + s.ids
}

// gitCommand is the server's git, against the bare repository bare when it is not empty, under an
// isolated environment of the server's own home (fixtureenv.Isolated), so it reads no
// configuration of the machine's, and with a fixed date, so a seed is the same commit each run.
func (s *Server) gitCommand(bare string, args ...string) *exec.Cmd {
	if bare != "" {
		args = append([]string{"--git-dir=" + bare}, args...)
	}
	command := exec.Command(s.git, args...)
	command.Env = append(fixtureenv.Isolated(s.home), "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
	return command
}

// gitOutput runs gitCommand with stdin and returns its standard output, trimmed; an error carries
// what git said.
func (s *Server) gitOutput(bare, stdin string, args ...string) (string, error) {
	command := s.gitCommand(bare, args...)
	command.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(command.Args[1:], " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// statusWriter keeps the status a handler answered with, for the request log. Every answer of the
// server goes out through it (serve). It defines no Write of its own: a body goes to the wrapped
// writer as the handler wrote it, so this type is no step between a request and a response body,
// and CodeQL's go/reflected-xss reads no ResponseWriter.Write call it can reach as one that might
// land in it. A handler that wrote no status answered net/http's 200, which serve logs.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// gitPath is a path of git's smart HTTP: /<owner>/<name>[.git]/ and one of its three endpoints.
var gitPath = regexp.MustCompile(`^/([^/]+)/([^/]+?)(?:\.git)?/(info/refs|git-upload-pack|git-receive-pack)$`)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	recorded := &statusWriter{ResponseWriter: w}
	defer func() {
		status := recorded.status
		if status == 0 {
			status = http.StatusOK
		}
		s.mu.Lock()
		s.requests = append(s.requests, fmt.Sprintf("%s %s%s -> %d", r.Method, r.Host, r.URL.RequestURI(), status))
		s.mu.Unlock()
	}()
	if match := gitPath.FindStringSubmatch(r.URL.Path); match != nil {
		s.serveGit(recorded, r, match[1], match[2], match[3])
		return
	}
	// An API answer is text/plain unless its handler names its own type, so no answer is sniffed
	// as HTML, whatever text of the request it carries back (a path's owner and name in a
	// refusal, a GraphQL variable in an error). Each handler that names one sets it (answer's
	// JSON, the archive's gzip, http.Error's plain text), which replaces this. A git answer is
	// left alone: git http-backend's CGI host adds the type the backend prints, and a type set
	// here first would be a second one.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	s.serveAPI(recorded, r)
}

// serveGit answers one request of git's smart HTTP for owner/name's endpoint, deciding who may
// read and push before git http-backend serves it.
func (s *Server) serveGit(w http.ResponseWriter, r *http.Request, owner, name, endpoint string) {
	push := endpoint == "git-receive-pack" || r.URL.Query().Get("service") == "git-receive-pack"
	user, password, presented := r.BasicAuth()
	s.mu.Lock()
	repo := s.repos[key(owner, name)]
	held := s.tokens[password]
	s.mu.Unlock()
	accepted := presented && user == ghconfig.GitUser && held != nil && held.live()
	switch {
	case !presented && repo != nil && repo.Public && !push:
		// GitHub serves a public repository's reads to a request with no credential.
	case !accepted:
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Invalid username or token. Password authentication is not supported for Git operations.", http.StatusUnauthorized)
		return
	case repo == nil || !held.reaches(repo):
		http.Error(w, "Repository not found.", http.StatusNotFound)
		return
	case push && !held.write:
		http.Error(w, fmt.Sprintf("Permission to %s/%s.git denied to %s.", owner, name, held.login), http.StatusForbidden)
		return
	}
	if push && r.Method == http.MethodPost && s.hookSet() {
		// A push the backend takes moves refs, and each ref it moved is one push event.
		before := s.refs(repo.Bare)
		s.backend.ServeHTTP(w, r)
		s.pushed(repo, held.login, before, s.refs(repo.Bare))
		return
	}
	s.backend.ServeHTTP(w, r)
}

// hookSet is whether the server delivers its events anywhere.
func (s *Server) hookSet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hook != nil
}

// Authority is a fresh P-256 certificate authority of a test's own (NewAuthority), valid from an
// hour before now for a day, which signs each leaf certificate a stand-in serves (Leaf): the fake
// GitHub's, and the kind rig's TLS sites' (internal/kindtest).
type Authority struct {
	Certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

// NewAuthority is a fresh Authority whose common name is name.
func NewAuthority(t testing.TB, name string) Authority {
	t.Helper()
	key := newKey(t)
	template := &x509.Certificate{SerialNumber: newSerial(t), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return Authority{Certificate: certificate, key: key}
}

// Leaf is a server certificate for names, the first its common name, that a signed, served alone
// with no root, and valid as long as a is.
func (a Authority) Leaf(t testing.TB, names ...string) tls.Certificate {
	t.Helper()
	key := newKey(t)
	template := &x509.Certificate{SerialNumber: newSerial(t), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: a.Certificate.NotBefore, NotAfter: a.Certificate.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, a.Certificate, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// PEM is a's certificate, PEM: what a trust store adds to take the leaves a signed.
func (a Authority) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.Certificate.Raw})
}

// newKey is a fresh P-256 key.
func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newSerial is a random certificate serial number under 2^62.
func newSerial(t testing.TB) *big.Int {
	t.Helper()
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// connectProxy answers each CONNECT, whatever host it names, with a tunnel to target, until the
// test ends, and returns its address.
func connectProxy(t testing.TB, target string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil || request.Method != http.MethodConnect {
					return
				}
				upstream, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer upstream.Close()
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
					return
				}
				go func() { _, _ = io.Copy(upstream, reader) }()
				_, _ = io.Copy(conn, upstream)
			}()
		}
	}()
	return listener.Addr().String()
}

// atoi is s as a positive int, or 0.
func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
