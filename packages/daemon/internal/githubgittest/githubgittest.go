// Package githubgittest holds the GitHub stand-in that a real git reaches as
// https://github.com/acme/widgets: a git http-backend behind a CONNECT proxy, with a certificate
// for github.com that only the git it is given trusts. A test that drives code which clones or
// fetches from GitHub stands one up and runs that code with the environment it answers (Env).
//
// It is its own package, and imports no workspace, so that internal/workspace's own tests and
// cmd/legion's round trip of the pane user's helper both use it: the helper provisions a real
// workspace from this stand-in, and its git runs as another Unix user, which is why the files
// this package writes are readable by every user of the host (Spec.Dir).
package githubgittest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// PackFailure is how the stand-in fails a pack request: with an HTTP status, or one of the two
// ways a connection breaks mid-transfer.
type PackFailure int

const (
	// CutShort sends half the answer, then closes the connection: HTTP/1.1.
	CutShort PackFailure = -1
	// ResetStream sends half the answer, then resets the stream: HTTP/2.
	ResetStream PackFailure = -2
)

// Spec is one stand-in: the bare repository it serves, the directory it writes its certificate
// into, whether it speaks HTTP/2, the token it accepts, and how it fails each pack request
// before it serves them.
type Spec struct {
	// Remote is the bare repository the stand-in serves as acme/widgets, which the caller seeds:
	// the stand-in reads it and writes nothing of it.
	Remote string
	// Dir is where the stand-in writes the certificate its git must trust. It is the caller's,
	// because every user that runs a git against this stand-in reads that file: under a pane
	// user the git is another user's, and a directory Go's own t.TempDir made is the test user's
	// alone.
	Dir string
	// HTTP2 serves over HTTP/2, which is how a pack answer can be reset mid-stream.
	HTTP2 bool
	// Token is the one password the stand-in accepts over Basic auth, as GitHub accepts an
	// installation token; Accept adds another.
	Token string
	// Failures is how each pack request fails before the stand-in serves them, one per request
	// and in order.
	Failures []PackFailure
}

// StandIn is a running stand-in: a git http-backend over TLS, reached through a CONNECT proxy.
type StandIn struct {
	// Remote is the bare repository it serves, as the spec named it: a test that needs the
	// repository to move pushes to it.
	Remote string

	env []string

	mu        sync.Mutex
	tokens    []string
	failures  []PackFailure
	attempts  int
	passwords []string
}

// New starts the stand-in and returns it; its server, its proxy and its files go when the test
// ends. A transfer presents its one-shot credential, which the stand-in requires over Basic auth
// as GitHub does, refusing any password but the ones it accepts. Each pack request (the protocol
// v2 `command=fetch` POST) fails the next of the spec's failures, then the stand-in serves them.
func New(t *testing.T, spec Spec) *StandIn {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the stand-in runs a real git http-backend: %v", err)
	}
	switch {
	case spec.Remote == "":
		t.Fatal("the GitHub stand-in names no bare repository to serve")
	case spec.Dir == "":
		t.Fatal("the GitHub stand-in names no directory to write its certificate into, which every user that runs a git against it reads")
	}
	root := t.TempDir()
	s := &StandIn{Remote: spec.Remote, tokens: []string{spec.Token}, failures: slices.Clone(spec.Failures)}
	if err := os.Mkdir(filepath.Join(root, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.Remote, filepath.Join(root, "acme", "widgets.git")); err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		s.mu.Lock()
		if ok {
			s.passwords = append(s.passwords, password)
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") {
				s.attempts++
			}
		}
		accepted := slices.Contains(s.tokens, password)
		s.mu.Unlock()
		if !ok || user != "x-access-token" || !accepted {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Invalid username or token.", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the request: %v", err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if packRequest(t, r, body) {
				s.mu.Lock()
				failure := PackFailure(0)
				if len(s.failures) > 0 {
					failure, s.failures = s.failures[0], s.failures[1:]
				}
				s.mu.Unlock()
				if failure != 0 {
					failPack(t, w, r, backend, failure)
					return
				}
			}
		}
		backend.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = spec.HTTP2
	ca, leaf := certificate(t)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	t.Cleanup(server.Close)
	caFile := filepath.Join(spec.Dir, "github-stand-in-ca.pem")
	// 0644: the git that trusts it can be another Unix user's, the pane user's, which reads this
	// file as everyone does. It holds a certificate, which is public by design, and no key.
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca}), 0o644); err != nil {
		t.Fatal(err)
	}
	s.env = []string{"GIT_SSL_CAINFO=" + caFile, "https_proxy=http://" + connectProxy(t, server.Listener.Addr().String()), "no_proxy=", "NO_PROXY="}
	return s
}

// Env is what a process must be told to reach the stand-in as https://github.com/acme/widgets:
// the certificate to trust and the proxy to go through, with every no-proxy rule cleared. It is
// given to the one runner that provisions, never to the test process.
func (s *StandIn) Env() []string {
	return slices.Clone(s.env)
}

// Attempts is how many transfers reached the stand-in: one authenticated ref advertisement each.
func (s *StandIn) Attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// Accept has the stand-in take token as well as the ones it already takes.
func (s *StandIn) Accept(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = append(s.tokens, token)
}

// Presented is every password git presented, in order.
func (s *StandIn) Presented() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.passwords)
}

// TokensPresented fails the test unless git presented the one-shot credential's token on every
// authenticated request, and on at least one per attempt.
func (s *StandIn) TokensPresented(t *testing.T, token string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == 0 || len(s.passwords) < s.attempts || slices.ContainsFunc(s.passwords, func(password string) bool { return password != token }) {
		t.Fatalf("git presented %q over %d attempts, want the provisioning token on every request", s.passwords, s.attempts)
	}
}

// packRequest is whether r, whose body is body, is a protocol v2 pack request.
func packRequest(t *testing.T, r *http.Request, body []byte) bool {
	t.Helper()
	if r.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Errorf("read the gzipped request: %v", err)
			return false
		}
		if body, err = io.ReadAll(reader); err != nil {
			t.Errorf("read the gzipped request: %v", err)
			return false
		}
	}
	return bytes.Contains(body, []byte("command=fetch"))
}

// uploadPackResultType is what git http-backend types the answer to a protocol v2 pack request,
// which is the one request failPack answers.
const uploadPackResultType = "application/x-git-upload-pack-result"

// failPack answers r, a pack request, as failure says.
func failPack(t *testing.T, w http.ResponseWriter, r *http.Request, backend http.Handler, failure PackFailure) {
	if failure > 0 {
		http.Error(w, "flaky", int(failure))
		return
	}
	answer := httptest.NewRecorder()
	backend.ServeHTTP(answer, r)
	for name, values := range answer.Header() {
		w.Header()[name] = values
	}
	w.Header().Del("Content-Length")
	// The stand-in answers git and never a browser: this is what git http-backend types a pack
	// answer, so the half-written body below is no HTML to anything that reads it.
	w.Header().Set("Content-Type", uploadPackResultType)
	w.WriteHeader(answer.Code)
	body := answer.Body.Bytes()
	_, _ = w.Write(body[:len(body)/2])
	w.(http.Flusher).Flush()
	if failure == ResetStream {
		panic(http.ErrAbortHandler)
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Errorf("cut the answer short: %v", err)
		return
	}
	_ = conn.Close()
}

// certificate is a CA's certificate, DER, and a certificate for github.com it signed.
func certificate(t *testing.T) ([]byte, tls.Certificate) {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	caKey, leafKey := key(), key()
	valid := time.Now()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stand-in CA"},
		NotBefore: valid.Add(-time.Hour), NotAfter: valid.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	ca, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "github.com"}, DNSNames: []string{"github.com"},
		NotBefore: valid.Add(-time.Hour), NotAfter: valid.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leaf, err := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return ca, tls.Certificate{Certificate: [][]byte{leaf}, PrivateKey: leafKey}
}

// connectProxy answers each CONNECT, whatever host it names, with a tunnel to target, and returns
// its address.
func connectProxy(t *testing.T, target string) string {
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
