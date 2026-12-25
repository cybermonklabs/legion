//go:build e2e

package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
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
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

func githubFixtureCert(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"api.github.com", "github.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func relayConnect(w http.ResponseWriter, address, unavailable string) {
	upstream, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		http.Error(w, unavailable, http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	downstream, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || rw.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(upstream, rw); _ = upstream.Close(); close(done) }()
	_, _ = io.Copy(downstream, upstream)
	_ = downstream.Close()
	<-done
}

func loopbackGitHub(t *testing.T, gitRoot, head string, answer func(http.ResponseWriter, *http.Request) bool) (string, string) {
	t.Helper()
	cert, certPEM := githubFixtureCert(t)
	ca := filepath.Join(t.TempDir(), "github-fixture.pem")
	if err := os.WriteFile(ca, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "github.com" {
			backend.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer != nil && answer(w, r) {
			return
		}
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
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
		case "/repos/acme/widgets":
			fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main","private":true}`)
		case "/repos/acme/widgets/git/ref/heads/main", "/repos/acme/widgets/branches/main":
			fmt.Fprintf(w, `{"object":{"sha":%q},"commit":{"sha":%q}}`, head, head)
		case "/repos/acme/widgets/git/refs":
			var ref struct{ Ref, SHA string }
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&ref) != nil ||
				!strings.HasPrefix(ref.Ref, "refs/heads/legion/") || ref.SHA != head {
				http.Error(w, "expected an issue branch at the fixture head", http.StatusBadRequest)
				return
			}
			cmd := exec.CommandContext(r.Context(), git, "update-ref", ref.Ref, head)
			cmd.Dir = filepath.Join(gitRoot, "acme", "widgets")
			cmd.Env = fixtureenv.Isolated(filepath.Dir(gitRoot))
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, fmt.Sprintf("create fixture branch: %v: %s", err, out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, ref.Ref, head)
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			http.Error(w, "fixture does not serve "+r.URL.Path, http.StatusNotFound)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "only the fixture GitHub address is available", http.StatusBadGateway)
			return
		}
		relayConnect(w, server.Listener.Addr().String(), "fixture GitHub did not answer")
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}
