package leakguard

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The guard reads a push's destination at the deployment's git server with the CA bundle the
// daemon names for that server's base URL alone: with both values in its environment it reads the
// selected base; the same bundle makes it trust no URL outside that base, neither the same server
// under another host name (localhost for 127.0.0.1, the one certificate valid for both) nor
// another server on another port, each signed by the bundle's own authority, and each read when
// its own base is selected, so what refused it was the base's scope and not its server or its
// name; without the values it trusts the system's authorities alone; and a bundle with no base, a
// base that is no https URL, or a base that carries user information refuses the read rather than
// reading under a trust nobody configured.
func TestTheGuardReadsTheDestinationWithTheOriginsBundleForItsBaseAlone(t *testing.T) {
	t.Parallel()
	authority := newGuardAuthority(t)
	home := t.TempDir()
	git := fixturegit.Isolated(t, home)
	work, bare := filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "widgets.git")
	git.Run(filepath.Dir(bare), fixturegit.InitBare(bare, "main")...)
	git.Run(filepath.Dir(work), fixturegit.InitWorkTree(work, "main")...)
	git.Run(work, "git", "commit", "--quiet", "--allow-empty", "-m", "the destination's one commit")
	git.Run(work, "git", "push", "--quiet", bare, "HEAD:refs/heads/main")
	tip := git.Run(work, "git", "rev-parse", "HEAD")
	selected := serveGuardOrigin(t, authority, bare)
	otherHost := guardAtLocalhost(t, selected)
	otherPort := serveGuardOrigin(t, authority, bare)

	envWith := func(extra ...string) []string {
		return slices.Concat(fixtureenv.Isolated(home), []string{"GIT_ALLOW_PROTOCOL=https", "HTTPS_PROXY=", "https_proxy=",
			"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost"}, extra)
	}
	under := func(base string) []string {
		return envWith(workspace.GitBaseURLVariable+"="+base, workspace.GitOriginCAFileVariable+"="+authority.file)
	}
	read := func(env []string, url string) ([]string, error) {
		return New(Options{Env: env}).destinationTips(bound(t), work, url)
	}

	for base, outside := range map[string][]string{selected: {otherHost, otherPort}, otherHost: {selected, otherPort}, otherPort: {selected, otherHost}} {
		ids, err := read(under(base), base+"/acme/widgets")
		if err != nil || !slices.Equal(ids, []string{tip}) {
			t.Fatalf("the read of the selected origin %s = %v, %v; want its one tip %s", base, ids, err, tip)
		}
		for _, url := range outside {
			if ids, err := read(under(base), url+"/acme/widgets"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "certificate") {
				t.Errorf("under the base %s, the read of %s, whose certificate the same authority signed = %v, %v; want a refusal of its certificate", base, url, ids, err)
			}
		}
	}
	if ids, err := read(envWith(), selected+"/acme/widgets"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "certificate") {
		t.Errorf("the read with no origin configured = %v, %v; want the system's trust alone, which refuses the server's certificate", ids, err)
	}
	for name, env := range map[string][]string{
		"a bundle with no base": envWith(workspace.GitOriginCAFileVariable + "=" + authority.file),
		"an http base":          envWith(workspace.GitBaseURLVariable+"="+strings.Replace(selected, "https://", "http://", 1), workspace.GitOriginCAFileVariable+"="+authority.file),
		"a base with user information": envWith(workspace.GitBaseURLVariable+"="+strings.Replace(selected, "https://", "https://x:y@", 1),
			workspace.GitOriginCAFileVariable+"="+authority.file),
	} {
		if ids, err := read(env, selected+"/acme/widgets"); err == nil || !strings.Contains(err.Error(), "the git origin the destination is read under") {
			t.Errorf("the read under %s = %v, %v; want it refused naming the git origin", name, ids, err)
		}
	}
}

// guardAuthority is a certificate authority of the test's own, its certificate's PEM in file.
type guardAuthority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	file        string
}

func newGuardAuthority(t *testing.T) guardAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "guard origin test authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return guardAuthority{certificate: certificate, key: key, file: file}
}

// serveGuardOrigin serves bare as acme/widgets under a real git http-backend over https at
// 127.0.0.1, its certificate for 127.0.0.1 and for localhost signed by authority, and returns the
// base URL at 127.0.0.1.
func serveGuardOrigin(t *testing.T, authority guardAuthority, bare string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the origin runs a real git http-backend: %v", err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bare, filepath.Join(root, "acme", "widgets")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(&cgi.Handler{Path: git, Root: "/git", Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"localhost"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		authority.certificate, &key.PublicKey, authority.key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return "https://" + server.Listener.Addr().String() + "/git"
}

// guardAtLocalhost is base, a URL serveGuardOrigin returned, with its host 127.0.0.1 named
// localhost: the same server, port and path, which its certificate is valid for under either name.
func guardAtLocalhost(t *testing.T, base string) string {
	t.Helper()
	rest, found := strings.CutPrefix(base, "https://127.0.0.1:")
	if !found {
		t.Fatalf("the origin's base %s is not at 127.0.0.1", base)
	}
	return "https://localhost:" + rest
}
