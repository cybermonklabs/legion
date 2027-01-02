package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

type reviewApprovalCLI struct {
	legion, gh, path string
}

func buildReviewApprovalCLI(t *testing.T) reviewApprovalCLI {
	t.Helper()
	cli := reviewApprovalCLI{gh: os.Getenv("LEGION_TEST_STOCK_GH"), path: os.Getenv("PATH")}
	if cli.gh == "" {
		var err error
		cli.gh, err = exec.LookPath("gh")
		if err != nil {
			t.Fatal(err)
		}
	}
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		relative := os.Getenv("LEGION_TEST_REVIEW_CLI")
		if relative == "" {
			t.Fatal("the Bazel review test target must declare the built Legion CLI")
		}
		cli.legion = filepath.Join(root, filepath.FromSlash(relative))
		return cli
	}
	cli.legion = filepath.Join(t.TempDir(), "legion")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-p=2", "-o", cli.legion, "github.com/sjawhar/legion/daemon/cmd/legion")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the Legion CLI: %v\n%s", err, output)
	}
	return cli
}

func (cli reviewApprovalCLI) run(t *testing.T, message, token string, provider http.Handler) error {
	t.Helper()
	_, command, found := strings.Cut(message, "\n")
	if !found {
		t.Fatal("the approval instructions have no command")
	}
	dir := t.TempDir()
	owners := filepath.Join(dir, "owners")
	config := ghconfig.Dir(owners, "acme")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{ghconfig.ConfigFile: ghconfig.Config, ghconfig.HostsFile: ghconfig.Hosts(token)} {
		if err := os.WriteFile(filepath.Join(config, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shim := "#!/bin/sh\nexec " + shellprefix.Literal(cli.legion) + " gh \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	proxy, roots := reviewApprovalProvider(t, provider)
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir + ":" + cli.path, "HOME=" + dir, "XDG_CACHE_HOME=" + dir,
		"LEGION_GH_PATH=" + cli.gh, "GH_CONFIG_DIR=" + config,
		"LEGION_GH_OWNERS_DIR=" + owners, "HTTPS_PROXY=" + proxy, "SSL_CERT_FILE=" + roots}
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, output)
	}
	return nil
}

func reviewApprovalProvider(t *testing.T, handler http.Handler) (proxy, roots string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"api.github.com"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	roots = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewUnstartedServer(handler)
	provider.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	provider.StartTLS()
	t.Cleanup(provider.Close)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "api.github.com:443" {
			http.Error(w, "only the fixture GitHub API is served", http.StatusForbidden)
			return
		}
		upstream, err := net.DialTimeout("tcp", provider.Listener.Addr().String(), time.Second)
		if err != nil {
			http.Error(w, "cannot reach the fixture GitHub API", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		if _, err := buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buf.Flush() != nil {
			return
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(upstream, buf)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
		<-done
	}))
	t.Cleanup(listener.Close)
	return strings.Replace(listener.URL, "://", "://"+cipheraddr.AirlockProxyUser+":fixture@", 1), roots
}
