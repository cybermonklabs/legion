package githubtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// GuardAttempt records a proxy request refused as GitHub or forwarded to another host.
type GuardAttempt struct {
	At                   time.Time
	Method, Host, Target string
}

// RejectedHandshake records a TLS handshake in which the client refused the fake GitHub's
// certificate. Such a client reached no fake GitHub route, so the Hub saw none of its calls.
type RejectedHandshake struct {
	At    time.Time
	Error string
}

func (h *Hub) startGuard() {
	ca, leaf := hubCertificate(h.t)
	h.caFile = hubWriteFile(h.t, filepath.Join(h.root, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca}))
	h.emptyCertDir = filepath.Join(h.root, "empty-certs")
	if err := os.Mkdir(h.emptyCertDir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	github := httptest.NewUnstartedServer(http.HandlerFunc(h.serve))
	github.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	github.Config.ErrorLog = log.New(hubServerLog{h}, "", log.LstdFlags)
	github.StartTLS()
	h.t.Cleanup(github.Close)
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, ResponseHeaderTimeout: 30 * time.Second}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.guard(w, r, github.Listener.Addr().String(), transport)
	}))
	h.proxyURL = proxy.URL
	h.t.Cleanup(func() {
		h.guardMu.Lock()
		h.guardClosed = true
		for conn := range h.tunnels {
			_ = conn.Close()
		}
		h.guardMu.Unlock()
		proxy.Close()
		transport.CloseIdleConnections()
	})
}

func hubCertificate(t testing.TB) ([]byte, tls.Certificate) {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, leafKey := key(), key()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "GitHub Hub CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), BasicConstraintsValid: true,
		IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"github.com", "api.github.com"},
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return caDER, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}
}

// ProxyURL returns the guard's HTTP proxy URL.
func (h *Hub) ProxyURL() string { return h.proxyURL }

// CAFile returns the path to the PEM certificate for this Hub's private CA.
func (h *Hub) CAFile() string { return h.caFile }

// hubServerLog keeps each handshake that the client ended with a TLS alert, and passes every line
// on to the standard logger's output as before. A client that only closes the connection sends no
// alert, so a process stopped mid-handshake is not kept.
type hubServerLog struct{ h *Hub }

func (w hubServerLog) Write(line []byte) (int, error) {
	if text := strings.TrimSpace(string(line)); strings.Contains(text, "TLS handshake error") && strings.Contains(text, "remote error: tls: ") {
		w.h.guardMu.Lock()
		w.h.rejected = append(w.h.rejected, RejectedHandshake{At: time.Now().UTC(), Error: text})
		w.h.guardMu.Unlock()
	}
	return log.Writer().Write(line)
}

// RejectedHandshakes returns the handshakes in which a client refused the Hub's certificate.
func (h *Hub) RejectedHandshakes() []RejectedHandshake {
	h.guardMu.Lock()
	defer h.guardMu.Unlock()
	return slices.Clone(h.rejected)
}

// Env returns overrides for subprocesses. Apply them after the inherited environment.
func (h *Hub) Env() []string {
	h.guardMu.Lock()
	direct := strings.Join(append([]string{"localhost", "127.0.0.0/8", "127.0.0.1", "::1"}, h.allow...), ",")
	h.guardMu.Unlock()
	return []string{
		"HTTPS_PROXY=" + h.proxyURL, "https_proxy=" + h.proxyURL,
		"HTTP_PROXY=" + h.proxyURL, "http_proxy=" + h.proxyURL,
		"NO_PROXY=" + direct, "no_proxy=" + direct,
		"SSL_CERT_FILE=" + h.caFile, "SSL_CERT_DIR=" + h.emptyCertDir,
		"GIT_SSL_CAINFO=" + h.caFile, "GIT_SSL_CAPATH=" + h.emptyCertDir,
		"NODE_EXTRA_CA_CERTS=" + h.caFile, "GH_HOST=",
		// Without it Node's fetch and node:https, in Node and in Bun, ignore the proxy and
		// trust their own roots, so the guard would not see them.
		"NODE_USE_ENV_PROXY=1",
	}
}

// AllowDirect adds exact non-GitHub hostnames or IP addresses to subsequent Env calls.
func (h *Hub) AllowDirect(hosts ...string) {
	h.guardMu.Lock()
	defer h.guardMu.Unlock()
	for _, host := range hosts {
		host = hubHost(host)
		if host == "" || strings.HasPrefix(host, ".") || strings.ContainsAny(host, ",* /\t\r\n") || githubOwned(host) ||
			(net.ParseIP(host) == nil && !strings.Contains(host, ".") && host != "localhost") {
			h.t.Errorf("invalid direct host for the GitHub Hub: %q", host)
			continue
		}
		h.allow = append(h.allow, host)
	}
}

// RealGitHub returns all GitHub requests refused by the guard, in observed order.
func (h *Hub) RealGitHub() []GuardAttempt {
	h.guardMu.Lock()
	defer h.guardMu.Unlock()
	return slices.Clone(h.real)
}

// Other returns all proxy requests to destinations outside GitHub.
func (h *Hub) Other() []GuardAttempt {
	h.guardMu.Lock()
	defer h.guardMu.Unlock()
	return slices.Clone(h.other)
}

// RequireNoRealGitHub reports a test failure if any request tried to reach real GitHub.
func (h *Hub) RequireNoRealGitHub(t testing.TB) {
	t.Helper()
	if attempts := h.RealGitHub(); len(attempts) != 0 {
		t.Errorf("GitHub guard refused %d requests to real GitHub: %+v", len(attempts), attempts)
	}
}

func hubHost(authority string) string {
	if host, _, err := net.SplitHostPort(authority); err == nil {
		authority = host
	}
	return strings.TrimRight(strings.ToLower(strings.Trim(authority, "[]")), ".")
}

func githubOwned(host string) bool {
	for _, domain := range []string{"github.com", "githubusercontent.com", "githubassets.com", "github.io", "ghcr.io", "githubapp.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func (h *Hub) guard(w http.ResponseWriter, r *http.Request, fixture string, transport *http.Transport) {
	target := r.Host
	if r.URL.Host != "" {
		target = r.URL.Host
	}
	host := hubHost(target)
	if r.Method == http.MethodConnect {
		_, port, err := net.SplitHostPort(target)
		if err == nil && port == "443" && (host == "github.com" || host == "api.github.com") {
			h.relay(w, r, fixture)
			return
		}
	}
	if !githubOwned(host) && githubOwned(hubHost(r.Host)) {
		target, host = r.Host, hubHost(r.Host)
	}
	attempt := GuardAttempt{At: time.Now().UTC(), Method: r.Method, Host: host, Target: target}
	h.guardMu.Lock()
	if githubOwned(host) {
		h.real = append(h.real, attempt)
		h.guardMu.Unlock()
		hubMessage(w, http.StatusForbidden, "GitHub guard refused "+target)
		return
	}
	h.other = append(h.other, attempt)
	h.guardMu.Unlock()
	if r.Method == http.MethodConnect {
		h.relay(w, r, target)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		hubMessage(w, http.StatusBadRequest, "Expected an absolute HTTP URL")
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	hubRemoveHopHeaders(out.Header)
	response, err := transport.RoundTrip(out)
	if err != nil {
		hubMessage(w, http.StatusBadGateway, err.Error())
		return
	}
	defer response.Body.Close()
	hubRemoveHopHeaders(response.Header)
	for k, values := range response.Header {
		w.Header()[k] = values
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func hubRemoveHopHeaders(header http.Header) {
	for _, line := range header.Values("Connection") {
		for name := range strings.SplitSeq(line, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}
}

func (h *Hub) relay(w http.ResponseWriter, r *http.Request, target string) {
	up, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(r.Context(), "tcp", target)
	if err != nil {
		hubMessage(w, http.StatusBadGateway, err.Error())
		return
	}
	defer up.Close()
	down, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	h.guardMu.Lock()
	if h.guardClosed {
		h.guardMu.Unlock()
		return
	}
	h.tunnels[down] = struct{}{}
	h.guardMu.Unlock()
	defer func() {
		h.guardMu.Lock()
		delete(h.tunnels, down)
		h.guardMu.Unlock()
	}()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffered.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(up, buffered); _ = up.Close() }()
	_, _ = io.Copy(down, up)
	_ = down.Close()
	<-done
}
