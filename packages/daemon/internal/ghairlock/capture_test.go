package ghairlock_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghairlock"
)

// newCA is a self-signed certificate authority named name, as one PEM block.
func newCA(name string) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// proxyCA is the airlock proxy's own certificate authority, which no system store holds.
var proxyCA = newCA("airlock proxy test CA")

const (
	capturePlaceholder = "airlock-placeholder-7"
	captureProxy       = "http://agent-secrets:" + capturePlaceholder + "@broker.internal.example:13381"
	captureEnd         = "2026-12-24T18:00:00Z"
)

// captureRig is what agent-secrets hands its child for one airlock name: the placeholder in the
// name's own variable, the proxy, the grant's id and end, and the trust bundle it wrote under
// XDG_RUNTIME_DIR with the grant's end beside it. The system store is a file and a directory of
// the test's own.
type captureRig struct {
	dir, bundle, out string
	env              map[string]string
	files, dirs      []string
}

func newCaptureRig(t *testing.T, bundle []byte, expires string) *captureRig {
	t.Helper()
	dir := t.TempDir()
	runtime := filepath.Join(dir, "run")
	bundleDir := filepath.Join(runtime, "agent-secrets", "airlock", "grant-7.0011223344556677")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &captureRig{dir: dir, bundle: filepath.Join(bundleDir, "ca-bundle.pem"), out: filepath.Join(dir, "capture.json")}
	for name, data := range map[string][]byte{r.bundle: bundle, filepath.Join(bundleDir, "expires"): []byte(expires)} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.env = map[string]string{
		"PATH": "/usr/bin:/bin", "XDG_RUNTIME_DIR": runtime, "TMPDIR": runtime,
		"GITHUB_WRITE": capturePlaceholder, "HTTPS_PROXY": captureProxy, "https_proxy": captureProxy,
		"CIPHER_GRANT_ID": "grant-7", "CIPHER_GRANT_EXPIRES_AT": captureEnd,
		"SSL_CERT_FILE": r.bundle, "CURL_CA_BUNDLE": r.bundle, "REQUESTS_CA_BUNDLE": r.bundle,
	}
	return r
}

// system makes the test's system store: file holds the first certificates, and a directory of
// one file per certificate the rest, beside a missing file and a missing directory before them.
func (r *captureRig) system(t *testing.T, file []byte, inDir ...[]byte) {
	t.Helper()
	etc := filepath.Join(r.dir, "etc")
	certs := filepath.Join(etc, "certs")
	if err := os.MkdirAll(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(etc, "ca-certificates.crt")
	if err := os.WriteFile(bundle, file, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, cert := range inDir {
		if err := os.WriteFile(filepath.Join(certs, "cert-"+string(rune('a'+i))+".pem"), cert, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.files = []string{filepath.Join(etc, "absent.crt"), bundle}
	r.dirs = []string{filepath.Join(etc, "absent"), certs}
}

func (r *captureRig) environ() []string {
	var environ []string
	for name, value := range r.env {
		environ = append(environ, name+"="+value)
	}
	slices.Sort(environ)
	return environ
}

func (r *captureRig) capture() error {
	return ghairlock.CaptureWithSystemRoots(r.environ(), "GITHUB_WRITE", r.out, r.files, r.dirs)
}

// captured is the capture file as the keeper reads it.
func (r *captureRig) captured(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(r.out)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("the capture file %s is no JSON object of strings: %v", data, err)
	}
	return fields
}

// The bundle agent-secrets wrote is the trust the command inherited, the system store, then the
// proxy's CA; the capture keeps the certificates the system store does not hold, the proxy's CA
// alone, which the relay adds to the system roots it already uses.
func TestCaptureKeepsOnlyTheProxysCA(t *testing.T) {
	t.Parallel()
	first, second, third := newCA("system root one"), newCA("system root two"), newCA("system root three")
	r := newCaptureRig(t, slices.Concat(first, second, third, proxyCA), captureEnd)
	r.system(t, slices.Concat(first, second), third)
	if err := r.capture(); err != nil {
		t.Fatal(err)
	}
	got := r.captured(t)
	want := map[string]string{
		"placeholder": capturePlaceholder, "proxy_url": captureProxy, "grant_id": "grant-7",
		"expires_at": captureEnd, "ca_pem": string(proxyCA),
	}
	for field, value := range want {
		if got[field] != value {
			t.Errorf("%s = %q, want %q", field, got[field], value)
		}
	}
	if info, err := os.Stat(r.out); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the capture file: %v, %v; want mode 0600, since it holds the placeholder", info, err)
	}
}

// A grant that lasts until its session ends has an empty end, and a command whose trust already
// reaches the proxy gets no bundle from agent-secrets: SSL_CERT_FILE is the one it inherited, with
// no expires file beside it, and the capture keeps no certificate.
func TestCaptureOfAGrantWithNoEndAndNoBundle(t *testing.T) {
	t.Parallel()
	r := newCaptureRig(t, nil, "")
	r.system(t, newCA("system root one"))
	r.env["CIPHER_GRANT_EXPIRES_AT"] = ""
	r.env["SSL_CERT_FILE"] = r.files[1]
	if err := r.capture(); err != nil {
		t.Fatal(err)
	}
	if got := r.captured(t); got["expires_at"] != "" || got["ca_pem"] != "" || got["grant_id"] != "grant-7" {
		t.Errorf("capture = %v, want grant-7 with no end and no CA", got)
	}
}

// A capture refuses what it cannot vouch for, writes nothing, and its error names the variable or
// the file at fault and never the placeholder: the keeper records the error as the attempt's reason.
func TestCaptureRefusesWhatItCannotVouchFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(r *captureRig)
		want string
	}{
		{"no placeholder", func(r *captureRig) { delete(r.env, "GITHUB_WRITE") }, "$GITHUB_WRITE"},
		{"a proxy of no airlock", func(r *captureRig) {
			r.env["HTTPS_PROXY"] = "http://someone:" + capturePlaceholder + "@broker.internal.example:13381"
		}, "HTTPS_PROXY"},
		{"another grant's proxy", func(r *captureRig) {
			r.env["HTTPS_PROXY"] = "http://agent-secrets:airlock-placeholder-other@broker.internal.example:13381"
		}, "HTTPS_PROXY"},
		{"no grant id", func(r *captureRig) { delete(r.env, "CIPHER_GRANT_ID") }, "CIPHER_GRANT_ID"},
		{"an agent-secrets that names no end", func(r *captureRig) { delete(r.env, "CIPHER_GRANT_EXPIRES_AT") }, "CIPHER_GRANT_EXPIRES_AT"},
		{"an end that is no time", func(r *captureRig) { r.env["CIPHER_GRANT_EXPIRES_AT"] = "tomorrow" }, "CIPHER_GRANT_EXPIRES_AT"},
		{"an end the bundle's expires file disagrees with", func(r *captureRig) {
			r.env["CIPHER_GRANT_EXPIRES_AT"] = "2026-12-24T19:00:00Z"
		}, "expires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCaptureRig(t, proxyCA, captureEnd)
			r.system(t, newCA("system root one"))
			tc.edit(r)
			err := r.capture()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("capture = %v, want a refusal naming %s", err, tc.want)
			}
			if strings.Contains(err.Error(), "airlock-placeholder") {
				t.Errorf("the refusal %q quotes a placeholder", err)
			}
			if _, statErr := os.Stat(r.out); !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("a refused capture wrote %s (%v)", r.out, statErr)
			}
		})
	}
}
