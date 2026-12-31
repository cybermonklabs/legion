//go:build linux

package curlwrapper

import (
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
	got, err := execute(t, exec.Command(w.path, args...), env...)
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

func TestCurlTrustsAnIssuerItsCallerNames(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	a := newAuthority(t, serve)
	for _, c := range []struct {
		name         string
		env, args    []string
		file, folder string
	}{
		{name: "--cacert", args: []string{"--cacert", a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "--capath", args: []string{"--capath", a.hashed}, file: w.roots, folder: a.hashed},
		{name: "SSL_CERT_FILE", env: []string{"SSL_CERT_FILE=" + a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "CURL_CA_BUNDLE", env: []string{"CURL_CA_BUNDLE=" + a.certificate}, file: a.certificate, folder: w.rootDir},
		{name: "SSL_CERT_DIR", env: []string{"SSL_CERT_DIR=" + a.hashed}, file: w.roots, folder: a.hashed},
		{name: "--cacert and data --next", args: []string{"--cacert", a.certificate, "--data", "--next"}, file: a.certificate, folder: w.rootDir},
		{name: "--cacert and data -:", args: []string{"--cacert", a.certificate, "-d", "-:"}, file: a.certificate, folder: w.rootDir},
		{name: "--cacert and data -: after -sd", args: []string{"--cacert", a.certificate, "-sd", "-:"}, file: a.certificate, folder: w.rootDir},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := w.curl(t, c.env, append(c.args, a.url)...)
			if got.code != 0 || got.stdout != body {
				t.Fatalf("curl exited %d with %q, want 0 with %q:\n%s", got.code, got.stdout, body, got.stderr)
			}
			if want := each(c.file, c.folder, 1); !slices.Equal(trusted(got.stderr), want) {
				t.Fatalf("curl trusted %q, want %q:\n%s", trusted(got.stderr), want, got.stderr)
			}
		})
	}
}

func TestCurlTrustsNoIssuerOfTheHostDirectory(t *testing.T) {
	t.Parallel()
	w := declaredCurl(t)
	a := newAuthority(t, serve)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte("insecure\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	curlrc := []string{"CURL_HOME=" + home}
	config := filepath.Join(t.TempDir(), "two-operations")
	if err := os.WriteFile(config, fmt.Appendf(nil, "url = %q\nnext\nurl = %q\n", a.url, a.url), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name      string
		env, args []string
		transfers int
	}{
		{"no option", nil, curlArguments(a.url), 1},
		{"--cacert", nil, curlArguments("--cacert", w.roots, a.url), 1},
		{"-q", curlrc, append([]string{"-q"}, curlArguments("--cacert", w.roots, a.url)...), 1},
		{"-qH", curlrc, append([]string{"-qH", "X-Check: ok"}, curlArguments(a.url)...), 1},
		{"--next", nil, curlArguments(a.url, "--next", "--cacert", w.roots, a.url), 2},
		{"-:", nil, curlArguments(a.url, "-:", "--cacert", w.roots, a.url), 2},
		{"-s:", nil, curlArguments(a.url, "-s:", "--cacert", w.roots, a.url), 2},
		{"-:s", nil, curlArguments(a.url, "-:s", "--cacert", w.roots, a.url), 2},
		{"--next and no option", nil, curlArguments(a.url, "--next", a.url), 2},
		{"-: and no option", nil, curlArguments(a.url, "-:", a.url), 2},
		{"a -K file whose next names no option", nil, curlArguments("-K", config), 2},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			got := w.run(t, r.env, r.args...)
			if want := each(w.roots, w.rootDir, r.transfers); got.code != 60 || !slices.Equal(trusted(got.stderr), want) {
				t.Fatalf("curl exited %d trusting %q, want 60 trusting %q:\n%s", got.code, trusted(got.stderr), want, got.stderr)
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
		t.Run("an issuer in "+place.path+" of a mount namespace", func(t *testing.T) {
			named := w.namespaced(t, a, place.target, place.named, curlArguments(a.url)...)
			if named.code != 0 || named.stdout != body {
				t.Fatalf("curl exited %d where its caller names %s, which holds the issuer, want 0:\n%s", named.code, place.path, named.stderr)
			}
			for _, r := range rows {
				if got := w.namespaced(t, a, place.target, r.env, r.args...); got.code != 60 {
					t.Errorf("%s: curl exited %d for an issuer that only %s holds, want 60 (peer verification failed):\n%s", r.name, got.code, place.path, got.stderr)
				}
			}
		})
	}
}

func (w wrapper) namespaced(t *testing.T, a authority, target string, env []string, args ...string) result {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, append([]string{w.path}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	got, err := execute(t, cmd, slices.Concat(env, []string{hostHelper + "=" + a.certificate, hostTarget + "=" + target})...)
	denied := func(e error) bool { return errors.Is(err, e) }
	switch {
	case err != nil && slices.ContainsFunc([]error{syscall.EPERM, syscall.EINVAL, syscall.ENOSPC, syscall.EUSERS}, denied):
		t.Skipf("this machine starts no user and mount namespace: %v", err)
	case err != nil:
		t.Fatalf("the namespace helper did not start: %v", err)
	case got.code == 125 && strings.HasPrefix(got.stderr, mountDenied):
		t.Skipf("this machine gives a user namespace no mount: %s", got.stderr)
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
	real, err := filepath.EvalSymlinks(w.path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	loaders, err := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(real)), "pkg", "musl", "lib", "ld-musl-*.so.1"))
	if err != nil || len(loaders) != 1 {
		t.Fatalf("the curl tool holds the musl loaders %q (%v), want one", loaders, err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "curl", "curl")
	for name, data := range map[string]string{
		path: string(script),
		filepath.Join(root, "pkg", "musl", "lib", filepath.Base(loaders[0])): "#!/bin/sh\nshift 3\nprintf '%s\\0' \"$@\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return wrapper{path: path}
}

//nolint:paralleltest // It writes the programs it runs, and a parallel test's fork can hold one open for writing (ETXTBSY).
func TestCurlPassesThePinnedRootsWhereEachOperationStarts(t *testing.T) {
	w := declaredCurl(t).printing(t)
	const pin = "PIN"
	for _, c := range []struct{ args, want []string }{
		{[]string{"U"}, []string{pin, "U"}},
		{[]string{"-q", "U"}, []string{"-q", pin, "U"}},
		{[]string{"--disable", "U"}, []string{"--disable", pin, "U"}},
		{[]string{"-qH", "X", "U"}, []string{"-q", pin, "-H", "X", "U"}},
		{[]string{"-qsH", "X", "U"}, []string{"-q", pin, "-sH", "X", "U"}},
		{[]string{"-qHX", "U"}, []string{"-q", pin, "-HX", "U"}},
		{[]string{"-q-x", "U"}, []string{"-q-x", pin, "U"}},
		{[]string{"-q:", "U"}, []string{"-q", pin, "-:", pin, "U"}},
		{[]string{"U", "--next", "U"}, []string{pin, "U", "--next", pin, "U"}},
		{[]string{"U", "-:", "U"}, []string{pin, "U", "-:", pin, "U"}},
		{[]string{"U", "-s:", "U"}, []string{pin, "U", "-s:", pin, "U"}},
		{[]string{"U", "-:s", "U"}, []string{pin, "U", "-:s", pin, "U"}},
		{[]string{"U", "-:H", "X"}, []string{pin, "U", "-:H", pin, "X"}},
		{[]string{"U", "--data", "--next", "U"}, []string{pin, "U", "--data", "--next", "U"}},
		{[]string{"U", "--expand-data", "--next", "U"}, []string{pin, "U", "--expand-data", "--next", "U"}},
		{[]string{"U", "--no-progress-meter", "--next", "U"}, []string{pin, "U", "--no-progress-meter", "--next", pin, "U"}},
		{[]string{"U", "--krb4", "--next", "U"}, []string{pin, "U", "--krb4", "--next", "U"}},
		{[]string{"U", "--config", "--next", "U"}, []string{pin, "U", "--config", "--next", "U"}},
		{[]string{"U", "-d", "-:", "U"}, []string{pin, "U", "-d", "-:", "U"}},
		{[]string{"U", "-sd", "-:", "U"}, []string{pin, "U", "-sd", "-:", "U"}},
		{[]string{"U", "-d:", "U"}, []string{pin, "U", "-d:", "U"}},
		{[]string{"U", "-H", "-s:", "U"}, []string{pin, "U", "-H", "-s:", "U"}},
		{[]string{"U", "-K", "-:", "U"}, []string{pin, "U", "-K", "-:", "U"}},
		{[]string{"U", "--", "--next"}, []string{pin, "U", "--", "--next"}},
		{[]string{"U", "--data", "--", "--next", "U"}, []string{pin, "U", "--data", "--", "--next", pin, "U"}},
		{[]string{"U", "-d"}, []string{pin, "U", "-d"}},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			got := w.run(t, []string{"SSL_CERT_FILE=F", "SSL_CERT_DIR=D"}, c.args...)
			passed := strings.Split(strings.TrimSuffix(got.stdout, "\x00"), "\x00")
			var want []string
			for _, a := range c.want {
				if a == pin {
					want = append(want, "--cacert", "F", "--capath", "D")
				} else {
					want = append(want, a)
				}
			}
			if got.code != 0 || !slices.Equal(passed, want) {
				t.Fatalf("the wrapper passed curl %q and exited %d, want %q and 0:\n%s", passed, got.code, want, got.stderr)
			}
		})
	}
}

var (
	valueOptions = regexp.MustCompile(`(?m)^ *case \$\{n#expand-\} in ([a-z0-9.|-]+)\) value=1 ;; esac$`)
	valueLetters = regexp.MustCompile(`(?m)^ *\[([[:alnum:]]+)\]\) \[ -n "\$n" \] \|\| value=1; break ;;$`)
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
