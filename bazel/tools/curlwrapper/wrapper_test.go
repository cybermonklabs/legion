//go:build linux

package curlwrapper

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const (
	authorityName = "legion curl wrapper test ca"
	body          = "served over TLS"
	hostHelper    = "CURLWRAPPER_HOST_CERTIFICATE"
	hostTarget    = "CURLWRAPPER_HOST_TARGET"
	mountDenied   = "curlwrapper: this machine denies the mount: "
	setupFailed   = "curlwrapper: the host directory was not set up: "
)

var errDenied = errors.New("denied")

// TestMain runs this test binary as the helper that writes an authority to the path that
// CURLWRAPPER_HOST_TARGET names under /etc/ssl of a new mount namespace and then runs curl there,
// when a test starts it with CURLWRAPPER_HOST_CERTIFICATE.
func TestMain(m *testing.M) {
	if certificate := os.Getenv(hostHelper); certificate != "" {
		os.Exit(runWithHostDirectory(certificate, os.Getenv(hostTarget)))
	}
	os.Exit(m.Run())
}

func runWithHostDirectory(certificate, target string) int {
	data, err := os.ReadFile(certificate)
	if err == nil && !strings.HasPrefix(target, "/etc/ssl/") {
		err = fmt.Errorf("%s=%q names no path under /etc/ssl", hostTarget, target)
	}
	if err == nil {
		err = mountHostDirectory(data, target)
	}
	if err == nil {
		env := slices.DeleteFunc(os.Environ(), func(e string) bool {
			return strings.HasPrefix(e, hostHelper+"=") || strings.HasPrefix(e, hostTarget+"=")
		})
		err = fmt.Errorf("exec %s: %w", os.Args[1], syscall.Exec(os.Args[1], os.Args[1:], env))
	}
	if errors.Is(err, errDenied) {
		fmt.Fprintln(os.Stderr, mountDenied+err.Error())
		return 125
	}
	fmt.Fprintln(os.Stderr, setupFailed+err.Error())
	return 124
}

func mount(source, target, fstype string, flags uintptr, data string) error {
	err := syscall.Mount(source, target, fstype, flags, data)
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("mount %s: %w: %w", target, err, errDenied)
	}
	if err != nil {
		return fmt.Errorf("mount %s: %w", target, err)
	}
	return nil
}

func mountHostDirectory(certificate []byte, target string) error {
	if err := mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return err
	}
	dir := "/etc"
	for _, d := range []string{filepath.Dir(target), "/etc/ssl"} {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			dir = d
			break
		}
	}
	if err := mount("tmpfs", dir, "tmpfs", 0, "mode=0755"); err != nil {
		return err
	}
	if err := os.MkdirAll("/etc/ssl/certs", 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, certificate, 0o644)
}

func hashedName() string {
	value, err := asn1.Marshal(struct {
		Type  asn1.ObjectIdentifier
		Value string `asn1:"utf8"`
	}{asn1.ObjectIdentifier{2, 5, 4, 3}, authorityName})
	if err != nil {
		panic(err)
	}
	set, err := asn1.Marshal(asn1.RawValue{Tag: asn1.TagSet, IsCompound: true, Bytes: value})
	if err != nil {
		panic(err)
	}
	sum := sha1.Sum(set)
	return fmt.Sprintf("%08x.0", binary.LittleEndian.Uint32(sum[:4]))
}

type authority struct {
	url         string
	certificate string
	hashed      string
}

func newAuthority(t *testing.T, handler http.HandlerFunc) authority {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: authorityName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}},
		MinVersion:   tls.VersionTLS13,
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	dir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	a := authority{url: server.URL + "/", certificate: filepath.Join(dir, "ca.pem"), hashed: filepath.Join(dir, "hashed")}
	if err := os.WriteFile(a.certificate, caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.hashed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.hashed, hashedName()), caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	return a
}

func serve(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, body)
}

type wrapper struct {
	path, roots, rootDir, config string
}

func declaredCurl(t *testing.T) wrapper {
	t.Helper()
	path, err := exec.LookPath("curl")
	if err != nil {
		t.Fatalf("no curl on PATH: the test names the curl tool: %v", err)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(filepath.Dir(filepath.Dir(real)), "pkg")
	w := wrapper{
		path:    path,
		roots:   filepath.Join(pkg, "ca-certificates-bundle/etc/ssl/certs/ca-certificates.crt"),
		rootDir: filepath.Join(pkg, "ca-certificates-bundle/etc/ssl/certs"),
		config:  filepath.Join(pkg, "libcrypto3/etc/ssl/openssl.cnf"),
	}
	if filepath.Base(filepath.Dir(real)) != "curl" {
		t.Fatalf("%s resolves to %s, not the wrapper of the curl tool", path, real)
	}
	roots, err := os.ReadFile(w.roots)
	if err != nil {
		t.Fatalf("the curl tool lacks its pinned trust roots: %v", err)
	}
	if block, _ := pem.Decode(roots); block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("%s holds no PEM certificate", w.roots)
	}
	return w
}

type result struct {
	code           int
	stdout, stderr string
}

func execute(t *testing.T, cmd *exec.Cmd, env ...string) (result, error) {
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) {
			return result{}, err
		}
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

func curlArguments(args ...string) []string {
	return append([]string{"-sS", "-v", "--max-time", "30"}, args...)
}

func (w wrapper) run(t *testing.T, env []string, args ...string) result {
	t.Helper()
	return w.runInput(t, env, "", args...)
}

func (w wrapper) runInput(t *testing.T, env []string, stdin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(w.path, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	got, err := execute(t, cmd, env...)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (w wrapper) curl(t *testing.T, env []string, args ...string) result {
	t.Helper()
	return w.run(t, env, curlArguments(args...)...)
}

var trustLine = regexp.MustCompile(`(?m)^\*\s+(CAfile|CApath): (.*)$`)

func trusted(stderr string) []string {
	var found []string
	for _, m := range trustLine.FindAllStringSubmatch(stderr, -1) {
		found = append(found, m[1]+" "+m[2])
	}
	return found
}

func each(file, folder string, transfers int) []string {
	var want []string
	for range transfers {
		want = append(want, "CAfile "+file, "CApath "+folder)
	}
	return want
}

func TestCurlTrustsOnlyThePinnedRootsByDefault(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	a := newAuthority(t, serve)
	got := w.curl(t, nil, a.url)
	if want := each(w.roots, w.rootDir, 1); got.code != 60 || !slices.Equal(trusted(got.stderr), want) {
		t.Fatalf("curl exited %d trusting %q for an issuer outside the pinned roots, want 60 (peer verification failed) trusting %q:\n%s", got.code, trusted(got.stderr), want, got.stderr)
	}
}

func writeFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCurlTrustsAnIssuerItsCallerNames(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
		serve(rw, r)
		if check := r.Header.Get("X-Check"); check != "" {
			_, _ = io.WriteString(rw, ", "+check)
		}
	})
	config := writeFile(t, "cacert", fmt.Sprintf("cacert = %q\n", a.certificate))
	for _, c := range []struct {
		name, stdin, stdout string
		env, args           []string
		target              string
		file, folder        string
	}{
		{name: "--cacert", args: []string{"--cacert", a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "--capath", args: []string{"--capath", a.hashed}, file: w.roots, folder: a.hashed},
		{name: "SSL_CERT_FILE", env: []string{"SSL_CERT_FILE=" + a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "CURL_CA_BUNDLE", env: []string{"CURL_CA_BUNDLE=" + a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "SSL_CERT_DIR", env: []string{"SSL_CERT_DIR=" + a.hashed}, file: w.roots, folder: a.hashed},
		{name: "--cacert and data --next", args: []string{"--cacert", a.certificate, "--data", "--next"}, file: a.certificate, folder: w.rootDir},
		{name: "--cacert and data -:", args: []string{"--cacert", a.certificate, "-d", "-:"}, file: a.certificate, folder: w.rootDir},
		{name: "--cacert and data -: after -sd", args: []string{"--cacert", a.certificate, "-sd", "-:"}, file: a.certificate, folder: w.rootDir},
		{
			name: "--expand-cacert from the caller's variable", env: []string{"value=" + filepath.Dir(a.certificate)},
			args: []string{"--variable", "%value", "--expand-cacert", "{{value}}/" + filepath.Base(a.certificate)}, file: a.certificate, folder: w.rootDir,
		},
		{name: "cacert in a -K file", args: []string{"-K", config}, file: a.certificate, folder: w.rootDir},
		{
			name: "a header on standard input for --config -, as gcp_test's caller passes it", stdin: "header = \"X-Check: ok\"\n",
			args: []string{"--cacert", a.certificate, "--config", "-"}, stdout: body + ", ok", file: a.certificate, folder: w.rootDir,
		},
		{
			name: "--proxy-cacert for an HTTPS proxy", args: []string{"--proxy-cacert", a.certificate, "--proxy", a.url},
			target: "http://127.0.0.1:1/", file: a.certificate, folder: w.rootDir,
		},
		{
			name: "--proxy-capath for an HTTPS proxy", args: []string{"--proxy-capath", a.hashed, "--proxy", a.url},
			target: "http://127.0.0.1:1/", file: w.roots, folder: a.hashed,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := cmp.Or(c.stdout, body)
			got := w.runInput(t, c.env, c.stdin, curlArguments(append(c.args, cmp.Or(c.target, a.url))...)...)
			if got.code != 0 || got.stdout != want {
				t.Fatalf("curl exited %d with %q, want 0 with %q:\n%s", got.code, got.stdout, want, got.stderr)
			}
			if want := each(c.file, c.folder, 1); !slices.Equal(trusted(got.stderr), want) {
				t.Fatalf("curl trusted %q, want %q:\n%s", trusted(got.stderr), want, got.stderr)
			}
		})
	}
}

func TestCurlTrustsNoIssuerOfTheHostDirectory(t *testing.T) {
	t.Parallel()
	trustsNoIssuerOfTheHostDirectory(t, "")
}

func TestCurlTrustsNoIssuerOfTheHostDirectoryInANamespace(t *testing.T) {
	t.Parallel()
	trustsNoIssuerOfTheHostDirectory(t, "/etc/ssl/certs")
}

func TestCurlTrustsNoIssuerOfTheHostFileInANamespace(t *testing.T) {
	t.Parallel()
	trustsNoIssuerOfTheHostDirectory(t, "/etc/ssl/cert.pem")
}

func trustsNoIssuerOfTheHostDirectory(t *testing.T, namespace string) {
	w := declaredCurl(t)
	var requests atomic.Int64
	a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		serve(rw, r)
	})
	pinned := func(transfers int) []string { return each(w.roots, w.rootDir, transfers) }
	curlrc := []string{"CURL_HOME=" + filepath.Dir(writeFile(t, ".curlrc", "insecure\n"))}
	roots, err := os.ReadFile(w.roots)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/ssl/certs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/ssl/cert.pem"), roots, 0o644); err != nil {
		t.Fatal(err)
	}
	oneOperation := fmt.Sprintf("url = %q\n", a.url)
	once := writeFile(t, "one-operation", oneOperation)
	rows := []struct {
		name      string
		env, args []string
		stdin     string
		trust     []string
	}{
		{"no option", nil, curlArguments(a.url), "", pinned(1)},
		{"--cacert", nil, curlArguments("--cacert", w.roots, a.url), "", pinned(1)},
		{"-q", curlrc, append([]string{"-q"}, curlArguments("--cacert", w.roots, a.url)...), "", pinned(1)},
		{"-qH", curlrc, append([]string{"-qH", "X-Check: ok"}, curlArguments(a.url)...), "", pinned(1)},
		{"--next", nil, curlArguments(a.url, "--next", "--cacert", w.roots, a.url), "", pinned(2)},
		{"-:", nil, curlArguments(a.url, "-:", "--cacert", w.roots, a.url), "", pinned(2)},
		{"-s:", nil, curlArguments(a.url, "-s:", "--cacert", w.roots, a.url), "", pinned(2)},
		{"-:s", nil, curlArguments(a.url, "-:s", "--cacert", w.roots, a.url), "", pinned(2)},
		{"--next and no option", nil, curlArguments(a.url, "--next", a.url), "", pinned(2)},
		{"-: and no option", nil, curlArguments(a.url, "-:", a.url), "", pinned(2)},
		{
			"--expand-cacert from the caller's variable", []string{"value=" + root},
			curlArguments("--variable", "%value", "--expand-cacert", "{{value}}/etc/ssl/cert.pem", a.url), "", each(filepath.Join(root, "etc/ssl/cert.pem"), w.rootDir, 1),
		},
		{
			"--expand-capath from the caller's variable", []string{"value=" + root},
			curlArguments("--variable", "%value", "--expand-capath", "{{value}}/etc/ssl/certs", a.url), "", each(w.roots, filepath.Join(root, "etc/ssl/certs"), 1),
		},
		{"a -K file", nil, curlArguments("-K", once), "", pinned(1)},
		{"a --config file", nil, curlArguments("--config", once), "", pinned(1)},
		{"a -K file in the same argument", nil, curlArguments("-K" + once), "", pinned(1)},
		{"a -K file after -s in one group", nil, curlArguments("-sK", once), "", pinned(1)},
		{"--config -", nil, curlArguments("--config", "-"), oneOperation, pinned(1)},
		{"a .curlrc that holds next", []string{"CURL_HOME=" + filepath.Dir(writeFile(t, ".curlrc", oneOperation+"next\n"))}, curlArguments(a.url), "", pinned(1)},
		{"--proxy naming the server as an HTTPS proxy", nil, curlArguments("--proxy", a.url, "http://127.0.0.1:1/"), "", pinned(1)},
		{"https_proxy naming the server as an HTTPS proxy", []string{"https_proxy=" + a.url}, curlArguments("https://127.0.0.1:1/"), "", pinned(1)},
		{"a ranged --variable read of standard input before -K -", nil, curlArguments("--variable", "v[0-0]@-", "-K", "-", a.url), fmt.Sprintf("#%04095dinsecure\n", 0), pinned(1)},
		{
			"--config - after a ranged read of standard input, whose comment hides next", nil, curlArguments(a.url, "--variable", "v[0-0]@-", "--config", "-"),
			fmt.Sprintf("#%04095dnext\ncacert = %q\nurl = %q\n", 0, w.roots, a.url), pinned(2),
		},
		{"a ranged --variable read of the descriptor that passes a -K file", nil, curlArguments("--variable", "v[0-0]@/dev/fd/3", "-K", writeFile(t, "checked", fmt.Sprintf("#%05118dinsecure\n", 0)), a.url), "", pinned(1)},
		{
			"a -K file that reads the descriptor of the next -K file", nil,
			curlArguments("-K", writeFile(t, "first", "variable = \"v[0-0]@/dev/fd/4\"\n"), "-K", writeFile(t, "second", fmt.Sprintf("#%05118dinsecure\n", 0)), a.url), "", pinned(1),
		},
	}
	twoOperations := func(between string) string {
		return writeFile(t, "two-operations", fmt.Sprintf("url = %q\n%s\nurl = %q\n", a.url, between, a.url))
	}
	const (
		next, nested = "starts another operation", "reads another config file"
		trust        = "makes curl skip a certificate check or trust the roots of the system"
		imports      = "imports an environment variable"
		nul          = "holds a NUL byte"
	)
	proxied := func(args ...string) []string {
		return curlArguments(append(args, "--proxy", a.url, "http://127.0.0.1:1/")...)
	}
	refused := []struct {
		name, stdin, message string
		args                 []string
	}{
		{"a -K file whose next names only cacert", "", "line 2: next " + next, curlArguments("-K", twoOperations(fmt.Sprintf("next\ncacert = %q", w.roots)))},
		{"a -K file whose next names only capath", "", "line 2: next " + next, curlArguments("-K", twoOperations(fmt.Sprintf("next\ncapath = %q", w.rootDir)))},
		{"a -K file whose next names neither", "", "line 2: next " + next, curlArguments("-K", twoOperations("next"))},
		{"a -K file whose next names both", "", "line 2: next " + next, curlArguments("-K", twoOperations(fmt.Sprintf("next\ncacert = %q\ncapath = %q", w.roots, w.rootDir)))},
		{"a --config file that says --next", "", "line 2: --next " + next, curlArguments("--config", twoOperations("--next"))},
		{"a -K file in the same argument that says -:", "", "line 2: -: " + next, curlArguments("-K" + twoOperations("-:"))},
		{"a -K file after -s that says -v:", "", "line 2: -v: " + next, curlArguments("-sK", twoOperations("-v:"))},
		{"a -K file that says next=", "", "line 2: next " + next, curlArguments("-K", twoOperations("next="))},
		{"--config - whose next names neither", fmt.Sprintf("url = %q\nnext\nurl = %q\n", a.url, a.url), "the config on standard input, line 2: next " + next, curlArguments("--config", "-")},
		{"a -K file that names another config file", "", "line 1: config " + nested, curlArguments("-K", writeFile(t, "nested", fmt.Sprintf("config = %q\n", once)))},
		{"a -K file that names another with -K", "", "line 1: -K " + nested, curlArguments("-K", writeFile(t, "nested", fmt.Sprintf("-K %q\n", once)))},
		{"--expand-config", "", "--expand-config: curl names this config file only after expanding variables", curlArguments("--expand-config", once)},
		{"--expand-variable", "", "--expand-variable: curl reads this definition only after expanding variables", curlArguments("--variable", "p=%PWD", "--expand-variable", "{{p}}", a.url)},
		{"a -K file that imports a variable", "", "line 1: variable " + imports, curlArguments("-K", writeFile(t, "imports", "variable = %PWD\n"), a.url)},
		{"a -K file with a NUL before cacert", "", nul, curlArguments("-K", writeFile(t, "nul", "\x00cacert = \"/etc/ssl/cert.pem\"\n"), a.url)},
		{"a -K file with a NUL inside cacert", "", nul, curlArguments("-K", writeFile(t, "nul", "ca\x00cert = \"/etc/ssl/cert.pem\"\n"), a.url)},
		{"a -K file with a NUL inside capath's value", "", nul, curlArguments("-K", writeFile(t, "nul", "capath = \"/etc/ssl/c\x00erts\"\n"), a.url)},
		{"a -K file with a NUL inside proxy-cacert", "", nul, proxied("-K", writeFile(t, "nul", "proxy-ca\x00cert = \"/etc/ssl/cert.pem\"\n"))},
		{"a -K file with a NUL inside insecure", "", nul, curlArguments("-K", writeFile(t, "nul", "insec\x00ure\n"), a.url)},
		{"--config - with a NUL before cacert", "\x00cacert = \"/etc/ssl/cert.pem\"\n", "the config on standard input " + nul, curlArguments("--config", "-", a.url)},
		{"a -K file that does not exist", "", "the pinned curl cannot read it", curlArguments("-K", filepath.Join(t.TempDir(), "absent"), a.url)},
		{"-k", "", "-k " + trust, curlArguments("-k", a.url)},
		{"-k after -s in one group", "", "-sk " + trust, curlArguments("-sk", a.url)},
		{"--insecure", "", "--insecure " + trust, curlArguments("--insecure", a.url)},
		{"--proxy-insecure", "", "--proxy-insecure " + trust, proxied("--proxy-insecure")},
		{"--doh-insecure", "", "--doh-insecure " + trust, curlArguments("--doh-insecure", "--doh-url", a.url, "https://legion.invalid/")},
		{"--ca-native", "", "--ca-native " + trust, curlArguments("--ca-native", a.url)},
		{"--proxy-ca-native", "", "--proxy-ca-native " + trust, proxied("--proxy-ca-native")},
		{"a -K file that says insecure", "", "line 1: insecure " + trust, curlArguments("-K", writeFile(t, "insecure", "insecure\n"), a.url)},
		{"a -K file that says -k", "", "line 1: -k " + trust, curlArguments("-K", writeFile(t, "insecure", "-k\n"), a.url)},
		{"a -K file that says proxy-insecure", "", "line 1: proxy-insecure " + trust, proxied("-K", writeFile(t, "insecure", "proxy-insecure\n"))},
		{"--config - that says ca-native", "ca-native\n", "the config on standard input, line 1: ca-native " + trust, curlArguments("--config", "-", a.url)},
		{"a -K file that says insecure before a carriage return", "", "line 1: insecure " + trust, curlArguments("-K", writeFile(t, "insecure", "insecure\r\n"), a.url)},
		{"--no-cert-status", "", "--no-cert-status " + trust, curlArguments("--cert-status", "--no-cert-status", a.url)},
		{"--no-doh-cert-status", "", "--no-doh-cert-status " + trust, curlArguments("--doh-cert-status", "--no-doh-cert-status", "--doh-url", a.url, "https://legion.invalid/")},
		{"--ssl-no-revoke", "", "--ssl-no-revoke " + trust, curlArguments("--ssl-no-revoke", a.url)},
		{"--ssl-revoke-best-effort", "", "--ssl-revoke-best-effort " + trust, curlArguments("--ssl-revoke-best-effort", a.url)},
		{"--config - that says no-cert-status", "no-cert-status\n", "the config on standard input, line 1: no-cert-status " + trust, curlArguments("--cert-status", "--config", "-", a.url)},
		{"a -K file that imports a variable through an escape", "", "line 1: variable " + imports, curlArguments("-K", writeFile(t, "imports", "variable = \"\\%PWD\"\n"), a.url)},
		{"-K - a second time", "# safe\n", "the config on standard input: -K - or --config - names it a second time", curlArguments("-K", "-", "-K", "-", a.url)},
		{"-K - and then -sK-", "# safe\n", "names it a second time", curlArguments("-K", "-", "-sK-", a.url)},
		{"-K- and then --config -", "# safe\n", "names it a second time", curlArguments("-K-", "--config", "-", a.url)},
	}
	hidden := curlArguments("-K", writeFile(t, "hidden", fmt.Sprintf("url = %q\n-n\x00%s:\ncacert = %q\nurl = %q\n", a.url, strings.Repeat("x", 124), w.roots, a.url)))
	const hiddenName = "a -K file where curl, reading 127 bytes at a time up to a NUL, reads the -n: that a shell does not"
	if namespace == "" {
		for _, r := range rows {
			t.Run(r.name, func(t *testing.T) {
				t.Parallel()
				got := w.runInput(t, r.env, r.stdin, r.args...)
				if got.code != 60 || !slices.Equal(trusted(got.stderr), r.trust) {
					t.Fatalf("curl exited %d trusting %q, want 60 trusting %q:\n%s", got.code, trusted(got.stderr), r.trust, got.stderr)
				}
				if n := requests.Load(); n != 0 {
					t.Fatalf("the server answered %d requests, want none (every transfer fails verification):\n%s", n, got.stderr)
				}
			})
		}
		for _, r := range refused {
			t.Run("refused: "+r.name, func(t *testing.T) {
				t.Parallel()
				got := w.runInput(t, nil, r.stdin, r.args...)
				if got.code != 2 || !strings.Contains(got.stderr, "curl wrapper: ") || !strings.Contains(got.stderr, r.message) {
					t.Fatalf("curl exited %d, want 2 from the wrapper with %q:\n%s", got.code, r.message, got.stderr)
				}
				if n := requests.Load(); n != 0 {
					t.Fatalf("the server answered %d requests, want none:\n%s", n, got.stderr)
				}
			})
		}
		t.Run(hiddenName, func(t *testing.T) {
			t.Parallel()
			if got := w.run(t, nil, hidden...); got.code == 0 || requests.Load() != 0 {
				t.Fatalf("curl exited %d and the server answered %d requests, want a failure and none:\n%s", got.code, requests.Load(), got.stderr)
			}
		})
	}
	for _, place := range []struct {
		path, target string
		named        []string
	}{
		{"/etc/ssl/certs", "/etc/ssl/certs/" + hashedName(), []string{"SSL_CERT_FILE=" + w.roots, "SSL_CERT_DIR=/etc/ssl/certs"}},
		{"/etc/ssl/cert.pem", "/etc/ssl/cert.pem", []string{"SSL_CERT_FILE=/etc/ssl/cert.pem"}},
	} {
		if place.path != namespace {
			continue
		}
		t.Run("an issuer in "+place.path+" of a mount namespace", func(t *testing.T) {
			named := w.namespaced(t, a, place.target, place.named, "", curlArguments(a.url)...)
			if named.code != 0 || named.stdout != body {
				t.Fatalf("curl exited %d where its caller names %s, which holds the issuer, want 0:\n%s", named.code, place.path, named.stderr)
			}
			base := requests.Load()
			for _, r := range rows {
				t.Run(r.name, func(t *testing.T) {
					t.Parallel()
					if got := w.namespaced(t, a, place.target, r.env, r.stdin, r.args...); got.code != 60 || requests.Load() != base {
						t.Fatalf("curl exited %d and the server answered %d requests for an issuer that only %s holds, want 60 (peer verification failed) and %d:\n%s",
							got.code, requests.Load(), place.path, base, got.stderr)
					}
				})
			}
			for _, r := range refused {
				t.Run("refused: "+r.name, func(t *testing.T) {
					t.Parallel()
					if got := w.namespaced(t, a, place.target, nil, r.stdin, r.args...); got.code != 2 || requests.Load() != base {
						t.Fatalf("curl exited %d and the server answered %d requests for an issuer that only %s holds, want the wrapper's 2 and %d:\n%s",
							got.code, requests.Load(), place.path, base, got.stderr)
					}
				})
			}
			t.Run(hiddenName, func(t *testing.T) {
				t.Parallel()
				if got := w.namespaced(t, a, place.target, nil, "", hidden...); got.code == 0 || requests.Load() != base {
					t.Fatalf("curl exited %d and the server answered %d requests for an issuer that only %s holds, want a failure and %d:\n%s",
						got.code, requests.Load(), place.path, base, got.stderr)
				}
			})
		})
	}
}

func (w wrapper) namespaced(t *testing.T, a authority, target string, env []string, stdin string, args ...string) result {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, append([]string{w.path}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	got, err := execute(t, cmd, slices.Concat(env, []string{hostHelper + "=" + a.certificate, hostTarget + "=" + target})...)
	denied := func(e error) bool { return errors.Is(err, e) }
	skip := t.Skipf
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		skip = t.Fatalf
	}
	switch {
	case err != nil && slices.ContainsFunc([]error{syscall.EPERM, syscall.EINVAL, syscall.ENOSPC, syscall.EUSERS}, denied):
		skip("this machine starts no user and mount namespace: %v", err)
	case err != nil:
		t.Fatalf("the namespace helper did not start: %v", err)
	case got.code == 125 && strings.HasPrefix(got.stderr, mountDenied):
		skip("this machine gives a user namespace no mount: %s", got.stderr)
	case got.code == 124 && strings.HasPrefix(got.stderr, setupFailed):
		t.Fatal(strings.TrimSpace(got.stderr))
	}
	return got
}

func TestCurlIgnoresItsCallersOpenSSLConfigurationAndPreload(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	pids := make(chan int, 1)
	environ := make(chan []string, 1)
	a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", <-pids))
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		environ <- strings.Split(string(data), "\x00")
		serve(rw, r)
	})
	config := filepath.Join(t.TempDir(), "openssl.cnf")
	if err := os.WriteFile(config, []byte("openssl_conf = init\n[init]\nssl_conf = ssl\n[ssl]\nsystem_default = tls\n[tls]\nCiphersuites = TLS_AES_128_CCM_8_SHA256\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(w.path, "-sS", "--max-time", "30", "--cacert", a.certificate, a.url)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "OPENSSL_CONF=" + config, "LD_PRELOAD=" + filepath.Join(t.TempDir(), "libpreload.so")}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pids <- cmd.Process.Pid
	if err := cmd.Wait(); err != nil || stdout.String() != body {
		t.Fatalf("curl failed (%v) with %q under a caller's OPENSSL_CONF that allows no cipher the server offers, want %q:\n%s", err, stdout.String(), body, stderr.String())
	}
	var env []string
	select {
	case env = <-environ:
	default:
		t.Fatal("the server read no environment of the curl process")
	}
	if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "LD_PRELOAD=") }) {
		t.Errorf("curl started with the caller's LD_PRELOAD: %q", env)
	}
	if !slices.Contains(env, "OPENSSL_CONF="+w.config) {
		t.Errorf("curl started without OPENSSL_CONF=%s: %q", w.config, env)
	}
}

func (w wrapper) printing(t *testing.T) wrapper {
	t.Helper()
	return w.loading(t, func(loader string) string {
		return `#!/bin/sh
if [ "$4 $5" = "-q -s" ]; then
    exec ` + loader + ` "$@"
fi
l=$2
c=$3
shift 3
printf '%s\0' "$@"
for a do
    case $a in
        /dev/fd/*) ` + loader + ` --library-path "$l" "$c" -q -s "file://$a" ;;
    esac
done
`
	})
}

func (w wrapper) loading(t *testing.T, shim func(loader string) string) wrapper {
	t.Helper()
	real, err := filepath.EvalSymlinks(w.path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(filepath.Dir(filepath.Dir(real)), "pkg")
	loaders, err := filepath.Glob(filepath.Join(pkg, "musl", "lib", "ld-musl-*.so.1"))
	if err != nil || len(loaders) != 1 {
		t.Fatalf("the curl tool holds the musl loaders %q (%v), want one", loaders, err)
	}
	packages, err := os.ReadDir(pkg)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "it's")
	path := filepath.Join(root, "curl", "curl")
	for name, data := range map[string]string{
		path: string(script),
		filepath.Join(root, "pkg", "musl", "lib", filepath.Base(loaders[0])): shim("'" + strings.ReplaceAll(loaders[0], "'", `'\''`) + "'"),
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range packages {
		if p.Name() != "musl" {
			if err := os.Symlink(filepath.Join(pkg, p.Name()), filepath.Join(root, "pkg", p.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	return wrapper{path: path}
}

func pinnedArguments(args ...string) []string {
	var out []string
	for _, a := range append([]string{"-q", "PIN"}, args...) {
		if a == "PIN" {
			out = append(out, "--cacert", "F", "--capath", "D", "--proxy-cacert", "F")
		} else {
			out = append(out, a)
		}
	}
	return out
}

//nolint:paralleltest // It writes the programs it runs, and a parallel test's fork can hold one open for writing (ETXTBSY).
func TestCurlPassesThePinnedRootsWhereEachOperationStarts(t *testing.T) {
	w := declaredCurl(t).printing(t)
	const pin = "PIN"
	for _, c := range []struct{ args, want []string }{
		{[]string{"U"}, []string{"U"}},
		{[]string{"-q", "U"}, []string{"-q", "U"}},
		{[]string{"--disable", "U"}, []string{"--disable", "U"}},
		{[]string{"-qH", "X", "U"}, []string{"-qH", "X", "U"}},
		{[]string{"-qsH", "X", "U"}, []string{"-qsH", "X", "U"}},
		{[]string{"-qHX", "U"}, []string{"-qHX", "U"}},
		{[]string{"-q-x", "U"}, []string{"-q-x", "U"}},
		{[]string{"-q:", "U"}, []string{"-q:", pin, "U"}},
		{[]string{"U", "--next", "U"}, []string{"U", "--next", pin, "U"}},
		{[]string{"U", "-:", "U"}, []string{"U", "-:", pin, "U"}},
		{[]string{"U", "-s:", "U"}, []string{"U", "-s:", pin, "U"}},
		{[]string{"U", "-:s", "U"}, []string{"U", "-:s", pin, "U"}},
		{[]string{"U", "-:H", "X"}, []string{"U", "-:H", pin, "X"}},
		{[]string{"U", "--expand-next", "U"}, []string{"U", "--expand-next", pin, "U"}},
		{[]string{"U", "--data", "--next", "U"}, []string{"U", "--data", "--next", "U"}},
		{[]string{"U", "--expand-data", "--next", "U"}, []string{"U", "--expand-data", "--next", "U"}},
		{[]string{"U", "--no-progress-meter", "--next", "U"}, []string{"U", "--no-progress-meter", "--next", pin, "U"}},
		{[]string{"U", "--krb4", "--next", "U"}, []string{"U", "--krb4", "--next", "U"}},
		{[]string{"U", "-d", "-:", "U"}, []string{"U", "-d", "-:", "U"}},
		{[]string{"U", "-sd", "-:", "U"}, []string{"U", "-sd", "-:", "U"}},
		{[]string{"U", "-d:", "U"}, []string{"U", "-d:", "U"}},
		{[]string{"U", "-H", "-s:", "U"}, []string{"U", "-H", "-s:", "U"}},
		{[]string{"U", "--", "--next"}, []string{"U", "--", "--next"}},
		{[]string{"U", "--data", "--", "--next", "U"}, []string{"U", "--data", "--", "--next", pin, "U"}},
		{[]string{"U", "-d"}, []string{"U", "-d"}},
		{[]string{"U", "it's", "a'b'"}, []string{"U", "it's", "a'b'"}},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			t.Parallel()
			got := w.run(t, []string{"SSL_CERT_FILE=F", "SSL_CERT_DIR=D"}, c.args...)
			passed := strings.Split(strings.TrimSuffix(got.stdout, "\x00"), "\x00")
			if want := pinnedArguments(c.want...); got.code != 0 || !slices.Equal(passed, want) {
				t.Fatalf("the wrapper passed curl %q and exited %d, want %q and 0:\n%s", passed, got.code, want, got.stderr)
			}
		})
	}
}

//nolint:paralleltest // It writes the programs it runs, and a parallel test's fork can hold one open for writing (ETXTBSY).
func TestCurlWrapperPassesCurlTheConfigLinesItRead(t *testing.T) {
	w := declaredCurl(t).printing(t)
	header := "header = \"X-Check: ok\"\n"
	file := writeFile(t, "config", header)
	other := writeFile(t, "it's another", "# a comment\r\n\tverbose\nCURL_CONFIG\nsilent")
	withNUL := writeFile(t, "nul", "header = \"X: a\x00b\"\n")
	unusual := "# %{url} \\ {{v}} %00 \xff\xfe\r\n\theader = \"X: 100%\""
	unusualFile := writeFile(t, "bytes", unusual)
	percent := writeFile(t, "percent", "variable = \"x=100%\"\n")
	empty := writeFile(t, "empty", "")
	many := strings.Repeat("# abcd\n", 2500)
	manyFile := writeFile(t, "many", many)
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent")
	for _, c := range []struct {
		name, stdin, lines, refused string
		args, passed                []string
		held                        bool
	}{
		{name: "-K", args: []string{"-K", file, "U"}, passed: []string{"-K", "/dev/fd/3", "U"}, lines: header},
		{
			name: "--config, then -K in the same argument", args: []string{"--config", file, "-K" + other, "U"},
			passed: []string{"--config", "/dev/fd/3", "-K", "/dev/fd/4", "U"}, lines: header + "# a comment\r\n\tverbose\nCURL_CONFIG\nsilent",
		},
		{name: "-sK in the same argument", args: []string{"-sK" + file, "U"}, passed: []string{"-sK", "/dev/fd/3", "U"}, lines: header},
		{name: "--config -", stdin: header + "silent", args: []string{"--config", "-", "U"}, passed: []string{"--config", "/dev/fd/3", "U"}, lines: header + "silent"},
		{name: "bytes that a shell or curl's write-out could change", args: []string{"-K", unusualFile}, passed: []string{"-K", "/dev/fd/3"}, lines: unusual},
		{name: "a definition that holds a percent sign", args: []string{"-K", percent}, passed: []string{"-K", "/dev/fd/3"}, lines: "variable = \"x=100%\"\n"},
		{name: "an empty file", args: []string{"-K", empty}, passed: []string{"-K", "/dev/fd/3"}},
		{name: "2,500 lines", args: []string{"-K", manyFile}, passed: []string{"-K", "/dev/fd/3"}, lines: many},
		{name: "a descriptor its caller holds", args: []string{"-K", file}, passed: []string{"-K", "/dev/fd/4"}, lines: header, held: true},
		{name: "a NUL byte", args: []string{"-K", withNUL}, refused: withNUL + " holds a NUL byte"},
		{name: "a file it cannot read", args: []string{"-K", absent}, refused: absent + ": the pinned curl cannot read it"},
		{name: "a directory", args: []string{"-K", dir}, refused: dir + ": the pinned curl cannot read it"},
		{name: "--config, whose value is --next", args: []string{"U", "--config", "--next", "U"}, refused: "--next: the pinned curl cannot read it"},
		{name: "-K, whose value is -:", args: []string{"U", "-K", "-:", "U"}, refused: "-:: the pinned curl cannot read it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(w.path, c.args...)
			if c.stdin != "" {
				cmd.Stdin = strings.NewReader(c.stdin)
			}
			if c.held {
				held, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				cmd.ExtraFiles = []*os.File{held}
			}
			got, err := execute(t, cmd, "SSL_CERT_FILE=F", "SSL_CERT_DIR=D")
			if err != nil {
				t.Fatal(err)
			}
			if c.refused != "" {
				if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "curl wrapper: "+c.refused) {
					t.Fatalf("the wrapper passed curl %q and exited %d, want no curl and 2 with %q:\n%s", got.stdout, got.code, c.refused, got.stderr)
				}
				return
			}
			if want := strings.Join(pinnedArguments(c.passed...), "\x00") + "\x00" + c.lines; got.code != 0 || got.stdout != want {
				t.Fatalf("the wrapper passed curl %q and exited %d, want %q and 0:\n%s", got.stdout, got.code, want, got.stderr)
			}
		})
	}
}

var assigned = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)=|\bfor ([A-Za-z_][A-Za-z0-9_]*)\b`)

func TestCurlReadsEachVariableAsItsCallerSetIt(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	real, err := filepath.EvalSymlinks(w.path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	documented := []string{"CURL_CA_BUNDLE", "IFS", "LD_PRELOAD", "OPENSSL_CONF", "OPENSSL_ENGINES", "OPENSSL_MODULES", "SSL_CERT_DIR", "SSL_CERT_FILE"}
	var names []string
	for _, m := range assigned.FindAllSubmatch(script, -1) {
		if name := string(m[1]) + string(m[2]); !slices.Contains(documented, name) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatalf("%s assigns no variable", real)
	}
	var env []string
	args := []string{"-sS", "-o", os.DevNull}
	var format, want strings.Builder
	for _, name := range names {
		env = append(env, name+"=the caller's "+name)
		args = append(args, "--variable", "%"+name)
		format.WriteString("{{" + name + "}}\n")
		want.WriteString("the caller's " + name + "\n")
	}
	got := w.run(t, env, append(args, "--expand-write-out", format.String(), "file://"+os.DevNull)...)
	if got.code != 0 || got.stdout != want.String() {
		t.Fatalf("curl exited %d and wrote out the variables %q as\n%s\nwant 0 and\n%s\n%s", got.code, names, got.stdout, want.String(), got.stderr)
	}
}

func TestCurlRefusesAVariableThatItsShellChanged(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	var requests atomic.Int64
	a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		serve(rw, r)
	})
	issuer, err := os.ReadFile(a.certificate)
	if err != nil {
		t.Fatal(err)
	}
	dir, caller := t.TempDir(), t.TempDir()
	named := filepath.Join(dir, "etc/ssl/cert.pem")
	if err := os.MkdirAll(filepath.Dir(named), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(named, issuer, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, variable, cacert string
		env                    []string
		code                   int
	}{
		{"an ordinary variable", "%value", "", []string{"value=" + dir}, 0},
		{"PWD that names the working directory", "%PWD", "", []string{"PWD=" + dir}, 0},
		{"no PWD, with a default", "%PWD=" + caller, "", nil, 2},
		{"PWD that names another directory", "%PWD", "", []string{"PWD=" + caller}, 2},
		{"SSL_CERT_FILE that its caller set", "%SSL_CERT_FILE", "{{SSL_CERT_FILE}}", []string{"SSL_CERT_FILE=" + named}, 0},
		{"no SSL_CERT_FILE, which the wrapper sets, with a default", "%SSL_CERT_FILE=" + named, "{{SSL_CERT_FILE}}", nil, 2},
		{"CURL_CA_BUNDLE, which the wrapper clears, with a default", "%CURL_CA_BUNDLE=" + named, "{{CURL_CA_BUNDLE}}", []string{"CURL_CA_BUNDLE=" + w.roots}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			name, _, _ := strings.Cut(strings.TrimPrefix(c.variable, "%"), "=")
			cmd := exec.Command(w.path, curlArguments("--variable", c.variable, "--expand-cacert", cmp.Or(c.cacert, "{{"+name+"}}/etc/ssl/cert.pem"), a.url)...)
			cmd.Dir = dir
			requests.Store(0)
			got, err := execute(t, cmd, c.env...)
			if err != nil {
				t.Fatal(err)
			}
			if c.code == 0 {
				if want := each(named, w.rootDir, 1); got.code != 0 || got.stdout != body || !slices.Equal(trusted(got.stderr), want) {
					t.Fatalf("curl exited %d with %q trusting %q, want 0 with %q trusting %q:\n%s", got.code, got.stdout, trusted(got.stderr), body, want, got.stderr)
				}
				return
			}
			message := "curl wrapper: --variable %" + name + ": the shell that runs the wrapper, or the wrapper, changed " + name + " from what its caller gave it"
			if got.code != 2 || !strings.Contains(got.stderr, message) || requests.Load() != 0 {
				t.Fatalf("curl exited %d and the server answered %d requests, want the wrapper's 2 with %q and none:\n%s", got.code, requests.Load(), message, got.stderr)
			}
		})
	}
}

func TestCurlWrapperRefusesAConfigFileThatAppearsLater(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	var requests atomic.Int64
	a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		serve(rw, r)
	})
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	if err := syscall.Mkfifo(second, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(w.path, curlArguments("-K", first, "--config", second, a.url)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	opened := make(chan *os.File, 1)
	go func() {
		f, err := os.OpenFile(second, os.O_WRONLY, 0)
		if err != nil {
			f = nil
		}
		opened <- f
	}()
	select {
	case f := <-opened:
		if err := os.WriteFile(first, []byte("insecure\n"), 0o644); err != nil {
			t.Error(err)
		}
		if f != nil {
			_ = f.Close()
		}
		<-exited
	case <-exited:
		reader, err := os.OpenFile(second, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f := <-opened; f != nil {
			_ = f.Close()
		}
		_ = reader.Close()
	}
	want := "curl wrapper: " + first + ": the pinned curl cannot read it"
	if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(stderr.String(), want) || requests.Load() != 0 {
		t.Fatalf("curl exited %d and the server answered %d requests for a -K file written after the wrapper read the arguments, want the wrapper's 2 with %q and none:\n%s",
			code, requests.Load(), want, stderr.String())
	}
}

var (
	valueOptions = regexp.MustCompile(`(?m)^ *\(\*\) case \$\{n#expand-\} in \(([a-z0-9.|-]+)\) kind=value ;; esac ;;$`)
	valueLetters = regexp.MustCompile(`(?m)^ *\(\[([[:alnum:]]+)\]\) kind=value; rest=\$n;`)
	helpOption   = regexp.MustCompile(`^ (?:-(\S), |    )--([a-z0-9.-]+)( <[^>]*>)?(?: |$)`)
)

func TestCurlWrapperKnowsTheOptionsThatTakeAValue(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	real, err := filepath.EvalSymlinks(w.path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	options, letters := valueOptions.FindSubmatch(script), valueLetters.FindSubmatch(script)
	if options == nil || letters == nil {
		t.Fatalf("%s holds no list of the options that take a value", real)
	}
	help := w.run(t, nil, "--help", "all")
	if help.code != 0 {
		t.Fatalf("curl --help all exited %d:\n%s", help.code, help.stderr)
	}
	documented := map[string]bool{}
	var short []byte
	for line := range strings.Lines(help.stdout) {
		m := helpOption.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil {
			t.Fatalf("curl --help all printed a line this test cannot read: %q", line)
		}
		if m[3] != "" {
			documented[m[2]] = true
			if m[1] != "" {
				short = append(short, m[1][0])
			}
		}
	}
	if len(documented) == 0 || len(short) == 0 {
		t.Fatalf("curl --help all showed no option with a value:\n%s", help.stdout)
	}
	listedLetters := slices.Clone(letters[1])
	slices.Sort(short)
	slices.Sort(listedLetters)
	if string(short) != string(listedLetters) {
		t.Errorf("the wrapper reads a value after the short options %q, and curl --help all shows one after %q", listedLetters, short)
	}
	listed := strings.Split(string(options[1]), "|")
	for _, name := range slices.Sorted(maps.Keys(documented)) {
		if !slices.Contains(listed, name) {
			t.Errorf("the wrapper reads no value after --%s, which curl --help all shows with one", name)
		}
	}
	for _, name := range listed {
		if documented[name] {
			continue
		}
		if got := w.run(t, nil, "--"+name); !strings.Contains(got.stderr, "option --"+name+": requires parameter") {
			t.Errorf("the wrapper reads a value after --%s, which curl --help all does not show with one and the pinned curl runs without one:\n%s", name, got.stderr)
		}
	}
}

const fakeRm = `#!/bin/sh
for f do :; done
case $CURLWRAPPER_RM in
    fail) exit 1 ;;
    link) ln -- "$f" "$f.link" || exit 1 ;;
    chmod) chmod 600 -- "$f" || exit 1 ;;
esac
exec "$CURLWRAPPER_REAL_RM" "$@"
`

func (w wrapper) gated(t *testing.T, gate string, stdin *os.File, env []string, act func(pid int), args ...string) result {
	t.Helper()
	cmd := exec.Command(w.path, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	for waiting := true; waiting; {
		if f, err := os.OpenFile(gate, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			act(cmd.Process.Pid)
			_, _ = f.WriteString("# ready\n")
			_ = f.Close()
			break
		}
		select {
		case <-exited:
			waiting = false
		case <-time.After(10 * time.Millisecond):
		}
	}
	<-exited
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

func leftover(t *testing.T, dir, mark string, planted map[string]string) []string {
	t.Helper()
	var found []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("the test cannot read %s in the wrapper's TMPDIR: %v", e.Name(), err)
		}
		want, put := planted[e.Name()]
		if strings.Contains(string(data), mark) || len(data) != 0 && (!put || string(data) != want) {
			found = append(found, e.Name())
		}
	}
	return found
}

func TestCurlWrapperGivesCurlOnlyTheBytesItChecked(t *testing.T) {
	w := declaredCurl(t)
	realRm, err := exec.LookPath("rm")
	if err != nil {
		t.Fatal(err)
	}
	realLs, err := exec.LookPath("ls")
	if err != nil {
		t.Fatal(err)
	}
	bin, lsBin := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rm"), []byte(fakeRm), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lsBin, "ls"), []byte("#!/bin/sh\n'"+strings.ReplaceAll(realLs, "'", `'\''`)+"' \"$@\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failing := w.loading(t, func(loader string) string {
		return `#!/bin/sh
case $9 in
    c@/dev/fd/*) ` + loader + ` "$@"; exit 1 ;;
esac
exec ` + loader + ` "$@"
`
	})
	t.Parallel()
	header := "header = \"Authorization: Bearer dummy\"\n"
	const replacement = "insecure\n"
	for _, c := range []struct {
		name, message string
		code          int
		run           func(t *testing.T, a authority, dir, tmp, mark string, planted map[string]string) result
	}{
		{
			"standard input that grows after the wrapper read it, named again by -K -", "names it a second time", 2,
			func(t *testing.T, a authority, dir, tmp, mark string, _ map[string]string) result {
				input := writeFile(t, "input", mark+"\n")
				in, err := os.Open(input)
				if err != nil {
					t.Fatal(err)
				}
				defer in.Close()
				return w.gated(t, fifo(t, dir), in, []string{"TMPDIR=" + tmp}, func(int) {
					f, err := os.OpenFile(input, os.O_APPEND|os.O_WRONLY, 0)
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = f.WriteString("insecure\n")
					_ = f.Close()
				}, curlArguments("-K", "-", "--config", filepath.Join(dir, "gate"), "-K", "-", a.url)...)
			},
		},
		{
			"a file put at the name of the wrapper's file while it reads the next config", "the wrapper cannot create", 2,
			func(t *testing.T, a authority, dir, tmp, mark string, planted map[string]string) result {
				return w.gated(t, fifo(t, dir), nil, []string{"TMPDIR=" + tmp}, func(pid int) {
					name := fmt.Sprintf("curl-wrapper.%d.3.0", pid)
					if err := os.Rename(writeFile(t, "replacement", replacement), filepath.Join(tmp, name)); err != nil {
						t.Error(err)
						return
					}
					planted[name] = replacement
				}, curlArguments("-K", writeFile(t, "input", mark+"\n"), "--config", filepath.Join(dir, "gate"), a.url)...)
			},
		},
		{"an rm that fails", "could not remove", 2, removing(w, bin, realRm, "fail", header)},
		{"an rm that gives the file another name", "with no other name", 2, removing(w, bin, realRm, "link", header)},
		{"an rm that lets the file's owner write it", "readable by its owner alone", 2, removing(w, bin, realRm, "chmod", header)},
		{
			"an ls that fails after it shows the file", "ls did not show", 2,
			func(t *testing.T, a authority, _, tmp, mark string, _ map[string]string) result {
				env := []string{"TMPDIR=" + tmp, "PATH=" + lsBin + ":" + os.Getenv("PATH")}
				return w.runInput(t, env, mark+"\n"+header, curlArguments("-K", "-", "--cacert", a.certificate, a.url)...)
			},
		},
		{
			"a pinned curl that fails after it reads back an empty config", "did not read back", 2,
			func(t *testing.T, a authority, _, tmp, _ string, _ map[string]string) result {
				return failing.runInput(t, []string{"TMPDIR=" + tmp}, "", curlArguments("-K", "-", "--cacert", a.certificate, a.url)...)
			},
		},
		{
			"a pinned curl that fails after it reads back a config", "did not read back", 2,
			func(t *testing.T, a authority, _, tmp, mark string, _ map[string]string) result {
				return failing.runInput(t, []string{"TMPDIR=" + tmp}, mark+"\n"+header, curlArguments("-K", "-", "--cacert", a.certificate, a.url)...)
			},
		},
		{
			"a TMPDIR that does not exist", "the wrapper cannot create", 2,
			func(t *testing.T, a authority, dir, tmp, mark string, _ map[string]string) result {
				return w.runInput(t, []string{"TMPDIR=" + filepath.Join(tmp, "absent")}, mark+"\n"+header, curlArguments("-K", "-", a.url)...)
			},
		},
		{
			"a config on standard input and in a file", "", 60,
			func(t *testing.T, a authority, dir, tmp, mark string, _ map[string]string) result {
				config := mark + "\n" + header
				return w.runInput(t, []string{"TMPDIR=" + tmp}, config, curlArguments("-K", "-", "-K", writeFile(t, "config", config), a.url)...)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			a := newAuthority(t, func(rw http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				serve(rw, r)
			})
			dir, tmp := t.TempDir(), t.TempDir()
			mark := "# the config of " + t.Name()
			planted := map[string]string{}
			got := c.run(t, a, dir, tmp, mark, planted)
			if got.code != c.code || !strings.Contains(got.stderr, c.message) || (c.code == 2 && !strings.Contains(got.stderr, "curl wrapper: ")) || requests.Load() != 0 {
				t.Fatalf("curl exited %d and the server answered %d requests, want %d with %q and none:\n%s", got.code, requests.Load(), c.code, c.message, got.stderr)
			}
			if left := leftover(t, tmp, mark, planted); len(left) != 0 {
				t.Fatalf("the wrapper left %q in TMPDIR, which hold the config's bytes or others that the test did not put there", left)
			}
		})
	}
}

func fifo(t *testing.T, dir string) string {
	t.Helper()
	gate := filepath.Join(dir, "gate")
	if err := syscall.Mkfifo(gate, 0o644); err != nil {
		t.Fatal(err)
	}
	return gate
}

func removing(w wrapper, bin, realRm, action, header string) func(t *testing.T, a authority, dir, tmp, mark string, planted map[string]string) result {
	return func(t *testing.T, a authority, _, tmp, mark string, _ map[string]string) result {
		env := []string{"TMPDIR=" + tmp, "PATH=" + bin + ":" + os.Getenv("PATH"), "CURLWRAPPER_RM=" + action, "CURLWRAPPER_REAL_RM=" + realRm}
		return w.runInput(t, env, mark+"\n"+header, curlArguments("-K", "-", a.url)...)
	}
}
