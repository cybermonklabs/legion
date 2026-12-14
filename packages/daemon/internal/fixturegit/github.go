package fixturegit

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

// PackFailure is how the GitHub stand-in fails a pack request: with an HTTP status, or one of the
// two ways a connection breaks mid-transfer.
type PackFailure int

const (
	// CutShort sends half the answer, then closes the connection: HTTP/1.1.
	CutShort PackFailure = -1
	// ResetStream sends half the answer, then resets the stream: HTTP/2.
	ResetStream PackFailure = -2
)

// GitHubStandIn is a real git http-backend that git reaches as https://github.com/acme/widgets:
// through a CONNECT proxy https_proxy names, with a certificate for github.com that
// GIT_SSL_CAINFO trusts, both supplied only to a command given Env. A transfer presents its
// one-shot credential, which the stand-in requires over Basic auth as GitHub does, refusing any
// password but token. Each pack request (the protocol v2 `command=fetch` POST) fails the next of
// failures' ways, then the stand-in serves them. It serves Remote, the bare repository it was
// made with, as acme/widgets.
type GitHubStandIn struct {
	// Remote is the bare repository the stand-in serves as acme/widgets.
	Remote string
	// Env is what a git's environment needs to reach the stand-in as github.com: the stand-in's
	// CA as GIT_SSL_CAINFO, and the proxy as https_proxy, with no host left out of it.
	Env []string

	mu        sync.Mutex
	tokens    []string
	failures  []PackFailure
	attempts  int
	passwords []string
}

// NewGitHubStandIn is a GitHubStandIn serving remote, over HTTP/2 where http2, that takes token.
// It runs the git first on the test process's PATH as its http-backend, and stops when the test
// ends.
func NewGitHubStandIn(tb testing.TB, remote string, http2 bool, token string, failures ...PackFailure) *GitHubStandIn {
	tb.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		tb.Fatalf("the stand-in runs a real git http-backend: %v", err)
	}
	root := tb.TempDir()
	s := &GitHubStandIn{Remote: remote, tokens: []string{token}, failures: failures}
	if err := os.Mkdir(filepath.Join(root, "acme"), 0o700); err != nil {
		tb.Fatal(err)
	}
	if err := os.Symlink(s.Remote, filepath.Join(root, "acme", "widgets.git")); err != nil {
		tb.Fatal(err)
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
				tb.Errorf("read the request: %v", err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if packRequest(tb, r, body) {
				s.mu.Lock()
				failure := PackFailure(0)
				if len(s.failures) > 0 {
					failure, s.failures = s.failures[0], s.failures[1:]
				}
				s.mu.Unlock()
				if failure != 0 {
					failPack(tb, w, r, backend, failure)
					return
				}
			}
		}
		backend.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = http2
	s.Env = startBehindProxy(tb, server, "github.com")
	return s
}

// packRequest is whether r, whose body is body, is a protocol v2 pack request.
func packRequest(tb testing.TB, r *http.Request, body []byte) bool {
	tb.Helper()
	if r.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			tb.Errorf("read the gzipped request: %v", err)
			return false
		}
		if body, err = io.ReadAll(reader); err != nil {
			tb.Errorf("read the gzipped request: %v", err)
			return false
		}
	}
	return bytes.Contains(body, []byte("command=fetch"))
}

// failPack answers r, a pack request, as failure says.
func failPack(tb testing.TB, w http.ResponseWriter, r *http.Request, backend http.Handler, failure PackFailure) {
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
	w.WriteHeader(answer.Code)
	body := answer.Body.Bytes()
	_, _ = w.Write(body[:len(body)/2])
	w.(http.Flusher).Flush()
	if failure == ResetStream {
		panic(http.ErrAbortHandler)
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		tb.Errorf("cut the answer short: %v", err)
		return
	}
	_ = conn.Close()
}

// startBehindProxy starts server over TLS with a certificate for host, which a CA of its own
// signed, stops it when the test ends, and answers what a git's environment needs to reach it as
// host: that CA as GIT_SSL_CAINFO, and a CONNECT proxy to it (connectProxy) as https_proxy, with
// no host left out of it.
func startBehindProxy(tb testing.TB, server *httptest.Server, host string) []string {
	tb.Helper()
	ca, leaf := hostCertificate(tb, host)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	tb.Cleanup(server.Close)
	caFile := filepath.Join(tb.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca}), 0o600); err != nil {
		tb.Fatal(err)
	}
	return []string{"GIT_SSL_CAINFO=" + caFile, "https_proxy=http://" + connectProxy(tb, server.Listener.Addr().String()), "no_proxy=", "NO_PROXY="}
}

// hostCertificate is a CA's certificate, DER, and a certificate for host it signed.
func hostCertificate(tb testing.TB, host string) ([]byte, tls.Certificate) {
	tb.Helper()
	key := func() *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			tb.Fatal(err)
		}
		return key
	}
	caKey, leafKey := key(), key()
	valid := time.Now()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stand-in CA"},
		NotBefore: valid.Add(-time.Hour), NotAfter: valid.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	ca, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		tb.Fatal(err)
	}
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: valid.Add(-time.Hour), NotAfter: valid.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leaf, err := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &leafKey.PublicKey, caKey)
	if err != nil {
		tb.Fatal(err)
	}
	return ca, tls.Certificate{Certificate: [][]byte{leaf}, PrivateKey: leafKey}
}

// connectProxy answers each CONNECT, whatever host it names, with a tunnel to target, and returns
// its address.
func connectProxy(tb testing.TB, target string) string {
	tb.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = listener.Close() })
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

// AttemptCount is how many transfers reached the stand-in: one authenticated ref advertisement
// each.
func (s *GitHubStandIn) AttemptCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// Accept has the stand-in take token as well as the one it was made with.
func (s *GitHubStandIn) Accept(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = append(s.tokens, token)
}

// Presented is every password git presented, in order.
func (s *GitHubStandIn) Presented() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.passwords)
}

// TokensPresented fails the test unless git presented token on every authenticated request, and on
// at least one per attempt.
func (s *GitHubStandIn) TokensPresented(tb testing.TB, token string) {
	tb.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attempts == 0 || len(s.passwords) < s.attempts || slices.ContainsFunc(s.passwords, func(password string) bool { return password != token }) {
		tb.Fatalf("git presented %q over %d attempts, want the provisioning token on every request", s.passwords, s.attempts)
	}
}
