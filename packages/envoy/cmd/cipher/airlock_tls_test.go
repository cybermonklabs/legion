package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const (
	tlsURLVar      = "CIPHER_AIRLOCK_TLS_URL"
	tlsTestOrigin  = "https://airlock.example:8443"
	tlsTestBound   = "api.example.com"
	tlsTestProxied = "https://agent-secrets:" + testAirlockPlaceholder + "@airlock.example:8443"
)

func tlsTestRelease() *AirlockRelease {
	return testRelease("AIRLOCK_ME", []string{tlsTestBound}, map[string]string{"value": testAirlockPlaceholder})
}

func tlsTestEnviron(t *testing.T, more ...string) []string {
	t.Helper()
	return append([]string{"XDG_RUNTIME_DIR=" + t.TempDir(), "HOME=" + t.TempDir()}, more...)
}

func tlsTestChild(t *testing.T, environ []string, release *AirlockRelease) ([]string, airlockFiles) {
	t.Helper()
	released := releasedOf(t, environ, nil, release)
	files, err := prepareProxyTrustForCommand(environ, released, release, "grant-one", nil, io.Discard)
	if err != nil {
		t.Fatalf("prepareProxyTrustForCommand: %v", err)
	}
	child, err := buildChildEnv(environ, released, release, files)
	if err != nil {
		t.Fatalf("buildChildEnv: %v", err)
	}
	return child, files
}

func curlrcOf(t *testing.T, files airlockFiles) (string, bool) {
	t.Helper()
	if files.bundle == "" {
		t.Fatal("the run wrote no bundle, so it named no directory to read a curlrc from")
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(files.bundle), ".curlrc"))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read the grant directory's curlrc: %v", err)
	}
	return string(data), true
}

func proxyTrustLines(files airlockFiles) string {
	return `proxy-cacert = "` + files.proxyRoots + `"` + "\n" + `proxy-capath = "` + files.proxyCAPath + `"` + "\n"
}

func hashedCADirectory(t *testing.T, pem []byte) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(file, pem, 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := exec.Command("openssl", "x509", "-hash", "-noout", "-in", file).Output()
	if err != nil {
		t.Fatalf("openssl x509 -hash: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.TrimSpace(string(hash))+".0"), pem, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTheAirlockTLSURLTakesTheReleasesPlaceInEveryProxySetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, origin, proxied string }{
		{"a host and a port", tlsTestOrigin, tlsTestProxied},
		{"a host alone", "https://airlock.example", "https://agent-secrets:" + testAirlockPlaceholder + "@airlock.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			child, files := tlsTestChild(t, tlsTestEnviron(t, tlsURLVar+"="+row.origin), tlsTestRelease())
			requireHeldBy(t, child, row.proxied, "GIT_CONFIG_VALUE_0", "HTTPS_PROXY", "https_proxy")
			requireGitPairs(t, child, proxyPairs(tlsTestBound, row.proxied)...)
			requireNoChildKey(t, child, "HTTP_PROXY")
			requireNoChildKey(t, child, "http_proxy")
			requireChildValue(t, child, "GIT_PROXY_SSL_CAINFO", files.proxyRoots)
			requireChildValue(t, child, "CURL_HOME", filepath.Dir(files.proxyRoots))
			if curlrc, ok := curlrcOf(t, files); !ok || curlrc != proxyTrustLines(files) {
				t.Errorf("the curlrc CURL_HOME names holds %q (written %v), want %q", curlrc, ok, proxyTrustLines(files))
			}
			requireAirlockRootsAlone(t, files, testAirlockCertificate)
		})
	}
	t.Run("roots the command trusts stay out of the TLS port's file", func(t *testing.T) {
		t.Parallel()
		inherited := proxyTestRoot(t, "a root the command trusts")
		child, files := tlsTestChild(t, tlsTestEnviron(t, tlsURLVar+"="+tlsTestOrigin, "SSL_CERT_FILE="+writeLoginFile(t, "inherited.pem", inherited)), tlsTestRelease())
		requireChildValue(t, child, "GIT_PROXY_SSL_CAINFO", files.proxyRoots)
		requireAirlockRootsAlone(t, files, testAirlockCertificate)
		if bundle, err := os.ReadFile(files.bundle); err != nil || !strings.Contains(string(bundle), inherited) {
			t.Errorf("the bundle %s lacks the root the command trusts (read error %v), want upstream trust kept", files.bundle, err)
		}
	})
	for _, row := range []struct{ name, setting string }{
		{"the control: unset, the release's own URL", "PATH=/usr/bin"},
		{"the control: set and empty, the release's own URL", tlsURLVar + "="},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			child, files := tlsTestChild(t, tlsTestEnviron(t, row.setting), tlsTestRelease())
			released := "http://agent-secrets:" + testAirlockPlaceholder + "@airlock.broker.example:3128"
			requireHeldBy(t, child, released, "GIT_CONFIG_VALUE_0", "HTTPS_PROXY", "https_proxy")
			requireNoChildKey(t, child, "GIT_PROXY_SSL_CAINFO")
			requireNoChildKey(t, child, "CURL_HOME")
			if curlrc, ok := curlrcOf(t, files); ok {
				t.Errorf("the grant directory holds a curlrc %q, want none outside the TLS port's runs", curlrc)
			}
		})
	}
	t.Run("a value-only release under the setting gets no proxy", func(t *testing.T) {
		t.Parallel()
		environ := tlsTestEnviron(t, tlsURLVar+"="+tlsTestOrigin)
		values := map[string]string{"PLAIN": "a-plain-value"}
		child, err := buildChildEnv(environ, releasedOf(t, environ, values, nil), nil, airlockFiles{})
		if err != nil {
			t.Fatalf("buildChildEnv: %v", err)
		}
		requireChildValue(t, child, "PLAIN", "a-plain-value")
		for _, key := range []string{"HTTPS_PROXY", "https_proxy", "GIT_PROXY_SSL_CAINFO", "CURL_HOME", "GIT_CONFIG_COUNT"} {
			requireNoChildKey(t, child, key)
		}
	})
}

func requireAirlockRootsAlone(t *testing.T, files airlockFiles, roots string) {
	t.Helper()
	if files.proxyRoots == "" || files.proxyRoots == files.bundle {
		t.Fatalf("the TLS port's roots file is %q beside the bundle %q, want a file of its own", files.proxyRoots, files.bundle)
	}
	if got, err := os.ReadFile(files.proxyRoots); err != nil || string(got) != roots {
		t.Errorf("the TLS port's roots file holds %q (read error %v), want the release's roots alone, %q", got, err, roots)
	}
	if filepath.Dir(files.proxyCAPath) != filepath.Dir(files.proxyRoots) {
		t.Fatalf("the TLS port's CA directory is %q, want one in the grant directory %q", files.proxyCAPath, filepath.Dir(files.proxyRoots))
	}
	if entries, err := os.ReadDir(files.proxyCAPath); err != nil || len(entries) != 0 {
		t.Errorf("the TLS port's CA directory %s holds %d entries (read error %v), want an empty directory", files.proxyCAPath, len(entries), err)
	}
}

//nolint:paralleltest // swaps systemTrustFiles (useSystemTrustFiles)
func TestTheAirlockTLSURLWritesTheAirlockRootsWhereTheCommandsStoresTrustThem(t *testing.T) {
	root := proxyTestRoot(t, "test proxy root of the TLS port")
	rootFile := writeLoginFile(t, "root.pem", root)
	useSystemTrustFiles(t, writeLoginFile(t, "ca-certificates.crt", root))
	release := tlsTestRelease()
	release.CACertificate = root
	run := func(t *testing.T, more ...string) ([]string, airlockFiles) {
		t.Helper()
		environ := append(tlsTestEnviron(t, more...), proxyStoreSettings(t, rootFile)...)
		released := releasedOf(t, environ, nil, release)
		files, err := prepareProxyTrustForCommand(environ, released, release, "grant-one", nil, io.Discard)
		if err != nil {
			t.Fatalf("prepareProxyTrustForCommand: %v", err)
		}
		child, err := buildChildEnv(environ, released, release, files)
		if err != nil {
			t.Fatalf("buildChildEnv: %v", err)
		}
		return child, files
	}
	t.Run("the control: with no TLS port the command keeps its own trust", func(t *testing.T) {
		child, files := run(t)
		if files != (airlockFiles{}) {
			t.Errorf("the run answered the files %+v, want none", files)
		}
		requireChildValue(t, child, "SSL_CERT_FILE", rootFile)
		requireNoChildKey(t, child, "GIT_PROXY_SSL_CAINFO")
		requireNoChildKey(t, child, "CURL_HOME")
	})
	t.Run("the TLS port", func(t *testing.T) {
		child, files := run(t, tlsURLVar+"="+tlsTestOrigin)
		requireHeldBy(t, child, tlsTestProxied, "GIT_CONFIG_VALUE_0", "HTTPS_PROXY", "https_proxy")
		requireChildValue(t, child, "GIT_PROXY_SSL_CAINFO", files.proxyRoots)
		requireChildValue(t, child, "CURL_HOME", filepath.Dir(files.proxyRoots))
		requireAirlockRootsAlone(t, files, root)
	})
}

func TestTheTLSPortsCurlrcReadsNoCurlrcOfTheCommand(t *testing.T) {
	t.Parallel()
	file := func(t *testing.T, dir, name, marker string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("header = "+curlQuoted(curlrcHeader+": "+marker)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return marker
	}
	curl, curlErr := exec.LookPath("curl")
	for _, row := range []struct {
		name string
		plan func(t *testing.T, curlHome, xdg, home string) (environ []string, read string)
	}{
		{"HOME's .curlrc", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return []string{"HOME=" + home}, file(t, home, ".curlrc", "HOME")
		}},
		{"CURL_HOME's .curlrc", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".curlrc", "HOME")
			return []string{"HOME=" + home, "CURL_HOME=" + curlHome}, file(t, curlHome, ".curlrc", "CURL_HOME")
		}},
		{"XDG_CONFIG_HOME's curlrc", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".curlrc", "HOME")
			file(t, xdg, ".curlrc", "XDG_CONFIG_HOME")
			return []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg}, file(t, xdg, "curlrc", "XDG_CONFIG_HOME")
		}},
		{"HOME's .config/curlrc", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return []string{"HOME=" + home}, file(t, home, ".config/curlrc", "HOME/.config")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			environ, read := row.plan(t, t.TempDir(), t.TempDir(), t.TempDir())
			environ = append(environ, "XDG_RUNTIME_DIR="+t.TempDir(), tlsURLVar+"="+tlsTestOrigin)
			_, files := tlsTestChild(t, environ, tlsTestRelease())
			if curlrc, ok := curlrcOf(t, files); !ok || curlrc != proxyTrustLines(files) {
				t.Errorf("the curlrc holds %q (written %v), want the TLS port's trust alone, %q", curlrc, ok, proxyTrustLines(files))
			}
			if curlErr != nil {
				return
			}
			readBy := newCurlrcReader(t)
			if alone := readBy(t, curl, environ); alone != read {
				t.Errorf("the control: curl alone sent the curlrc marker %q, want %q", alone, read)
			}
			if wrapped := readBy(t, curl, append(withoutSetting(environ, curlHomeVar), curlHomeVar+"="+filepath.Dir(files.curlrc))); wrapped != "" {
				t.Errorf("curl under the run's CURL_HOME sent the command's curlrc marker %q, want none", wrapped)
			}
		})
	}
}

const curlrcHeader = "X-Curlrc"

func newCurlrcReader(t *testing.T) func(t *testing.T, curl string, environ []string) string {
	t.Helper()
	headers := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get(curlrcHeader)
	}))
	t.Cleanup(server.Close)
	return func(t *testing.T, curl string, environ []string) string {
		t.Helper()
		cmd := exec.Command(curl, "-sS", "--max-time", "10", server.URL)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, environ...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("curl %s: %v: %s", server.URL, err, out)
		}
		return <-headers
	}
}

func TestAnAirlockTLSURLThatIsNoHTTPSOriginRefusesTheRelease(t *testing.T) {
	t.Parallel()
	const secret = "hunter2-tls-url"
	for _, value := range []string{
		"http://airlock.example:8443",
		"HTTPS://airlock.example:8443",
		"airlock.example:8443",
		"https://",
		"https://airlock.example:8443/",
		"https://airlock.example:8443/proxy",
		"https://airlock.example:8443?" + secret,
		"https://airlock.example:8443#" + secret,
		"https://agent-secrets:" + secret + "@airlock.example:8443",
		"https://" + secret + "@airlock.example:8443",
		"https://127.0.0.1:8443",
		"https://[::1]:8443",
		"https://2130706433:8443",
		"https://0x7f000001:8443",
		"https://airlock.example:0",
		"https://airlock.example:65536",
		"https://airlock.example:",
		"https://airlock.example:08443",
		"https://airlock_example:8443",
		"https://-airlock.example:8443",
		"https://airlock..example:8443",
		"https://airlock.example.:8443",
		"https://%61irlock.example:8443",
		" https://airlock.example:8443",
	} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			_, err := releasedVariables(tlsTestEnviron(t, tlsURLVar+"="+value), nil, nil, tlsTestRelease())
			var refused *releaseRefusal
			if !errors.As(err, &refused) {
				t.Fatalf("releasedVariables answered %v, want a refusal of the release", err)
			}
			if msg := err.Error(); !strings.Contains(msg, tlsURLVar) || slices.ContainsFunc([]string{secret, "airlock.example", "airlock_example", "127.0.0.1", "::1", "2130706433", "0x7f000001"}, func(shown string) bool { return strings.Contains(msg, shown) }) {
				t.Errorf("the refusal %q does not name %s, or prints its value", err, tlsURLVar)
			}
		})
	}
	for _, value := range []string{tlsTestOrigin, "https://airlock.example", "https://localhost:1", "https://a-b.example:65535", "https://xn--bcher-kva.example:443"} {
		t.Run("the control: "+value, func(t *testing.T) {
			t.Parallel()
			if _, err := releasedVariables(tlsTestEnviron(t, tlsURLVar+"="+value), nil, nil, tlsTestRelease()); err != nil {
				t.Errorf("releasedVariables: %v, want the origin taken", err)
			}
		})
	}
	t.Run("the control: a value-only release runs under a refused value", func(t *testing.T) {
		t.Parallel()
		if _, err := releasedVariables(tlsTestEnviron(t, tlsURLVar+"=http://airlock.example:8443"), nil, map[string]string{"PLAIN": "a-plain-value"}, nil); err != nil {
			t.Errorf("releasedVariables: %v, want the values released, since no proxy is used", err)
		}
	})
}

func TestAVariableTheTLSPortsRunWritesIsRefused(t *testing.T) {
	t.Parallel()
	for _, variable := range []string{"GIT_PROXY_SSL_CAINFO", "CURL_HOME"} {
		t.Run("UONE whose release names "+variable, func(t *testing.T) {
			t.Parallel()
			release := proxyRelease(t, "UONE", variable).servedRelease(t).Airlock
			runtime := t.TempDir()
			environ := []string{"XDG_RUNTIME_DIR=" + runtime, "HOME=" + t.TempDir(), tlsURLVar + "=" + tlsTestOrigin}
			released := releasedOf(t, environ, nil, release)
			_, err := prepareProxyTrustForCommand(environ, released, release, "grant-stand-in", nil, io.Discard)
			var refused *releaseRefusal
			if !errors.As(err, &refused) || !strings.Contains(err.Error(), "UONE") || !strings.Contains(err.Error(), variable) {
				t.Errorf("prepareProxyTrustForCommand answered %v, want a refusal of the release that names UONE and %s", err, variable)
			}
			requireNothingInTheAirlockRoot(t, runtime)
		})
		t.Run("the control: UONE whose release names "+variable+" with no TLS port", func(t *testing.T) {
			t.Parallel()
			release := proxyRelease(t, "UONE", variable).servedRelease(t).Airlock
			child, _ := tlsTestChild(t, tlsTestEnviron(t), release)
			requireChildValue(t, child, variable, capturePlaceholder(1))
		})
	}
	t.Run("UONE=HTTPS_PROXY", func(t *testing.T) {
		t.Parallel()
		release := proxyRelease(t, "UONE", "ANTHROPIC_ADMIN_TOKEN").servedRelease(t).Airlock
		_, err := releasedVariables(tlsTestEnviron(t, tlsURLVar+"="+tlsTestOrigin), []nameArg{{Name: "UONE", Variable: "HTTPS_PROXY", hasVariable: true}}, nil, release)
		var refused *releaseRefusal
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "UONE") || !strings.Contains(err.Error(), "HTTPS_PROXY") {
			t.Errorf("releasedVariables answered %v, want a refusal of the release that names UONE and HTTPS_PROXY", err)
		}
	})
}

type tlsAirlockStandIn struct {
	tunnels          *tunnelStandIn
	origin           tls.Certificate
	requiredPodProof string

	mu   sync.Mutex
	seen tlsAirlockSeen
}

type tlsAirlockSeen struct {
	dropped                      int
	connects, auths, calls, kept []string
	podProofs, originPodProofs   []string
}

func (s tlsAirlockSeen) droppedBeforeAnyCONNECT() bool {
	return s.dropped > 0 && len(s.connects) == 0 && len(s.calls) == 0
}

func newTLSAirlockStandIn(t *testing.T, proxySigner, originSigner *proxyrulestest.Authority, originHost string) *tlsAirlockStandIn {
	return newTLSAirlockWithPodProof(t, proxySigner, originSigner, originHost, "")
}

func newTLSAirlockWithPodProof(t *testing.T, proxySigner, originSigner *proxyrulestest.Authority, originHost, requiredProof string) *tlsAirlockStandIn {
	t.Helper()
	leaf, _, err := proxySigner.Leaf([]string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	origin, _, err := originSigner.Leaf([]string{originHost})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	p := &tlsAirlockStandIn{tunnels: newTunnelStandIn(listener), origin: *origin, requiredPodProof: requiredProof}
	p.tunnels.start(t, p.tunnel)
	return p
}

func (p *tlsAirlockStandIn) url() string {
	return "https://localhost:" + strconv.Itoa(p.tunnels.listener.Addr().(*net.TCPAddr).Port)
}

func (p *tlsAirlockStandIn) tunnel(conn net.Conn) {
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	p.mu.Lock()
	if err != nil {
		p.seen.dropped++
	} else {
		p.seen.connects = append(p.seen.connects, request.Method+" "+request.RequestURI)
		p.seen.auths = append(p.seen.auths, request.Header.Get("Proxy-Authorization"))
		p.seen.podProofs = append(p.seen.podProofs, request.Header.Values("Cipher-Managed-Pod-Token")...)
	}
	p.mu.Unlock()
	switch {
	case err != nil:
	case request.Method != http.MethodConnect ||
		(p.requiredPodProof != "" && request.Header.Get("Cipher-Managed-Pod-Token") != p.requiredPodProof):
		refuseTunnel(conn)
	default:
		tunnelTo(conn, reader, p.origin, func(request *http.Request) string {
			p.mu.Lock()
			p.seen.calls = append(p.seen.calls, request.Method+" "+request.RequestURI)
			p.seen.originPodProofs = append(p.seen.originPodProofs, request.Header.Values("Cipher-Managed-Pod-Token")...)
			if kept := request.Header.Get("X-Kept-From-Curlrc"); kept != "" {
				p.seen.kept = append(p.seen.kept, kept)
			}
			p.mu.Unlock()
			return "HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\nreached-origin\n"
		})
	}
}

func (p *tlsAirlockStandIn) take(t *testing.T) tlsAirlockSeen {
	t.Helper()
	p.tunnels.settle(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := p.seen
	p.seen = tlsAirlockSeen{}
	return seen
}

const tlsClientURLVar = "CIPHER_TEST_TLS_CLIENT_URL"

func TestAirlockTLSGoClientChild(t *testing.T) {
	target := os.Getenv(tlsClientURLVar)
	if target == "" {
		t.Skip("subprocess of TestACommandReachesAnOriginThroughTheAirlocksTLSPort")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 30 * time.Second}
	answer, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	os.Stdout.Write(body)
}

func TestACommandReachesAnOriginThroughTheAirlocksTLSPort(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	release, err := proxyrulestest.NewAuthority("stand-in airlock of the TLS port")
	if err != nil {
		t.Fatal(err)
	}
	other, err := proxyrulestest.NewAuthority("stand-in of another authority")
	if err != nil {
		t.Fatal(err)
	}
	const origin = "origin.example.com"
	otherRoots, releaseRoots := filepath.Join(t.TempDir(), "other-roots.pem"), filepath.Join(t.TempDir(), "release-roots.pem")
	if err := os.WriteFile(otherRoots, other.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(releaseRoots, release.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	curlAlone := func(t *testing.T, p *tlsAirlockStandIn, home string, wrap ...string) (stdout, stderr string, err error) {
		t.Helper()
		words := slices.Concat(wrap, []string{"curl", "-sS", "--max-time", "30", "--proxy", p.url(), "--proxy-cacert", releaseRoots, "--cacert", releaseRoots, "https://" + origin + "/curl"})
		cmd := exec.Command(words[0], words[1:]...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err = cmd.Run()
		return out.String(), errOut.String(), err
	}
	requireDropped := func(t *testing.T, p *tlsAirlockStandIn, stdout, stderr string, exit int) {
		t.Helper()
		if seen := p.take(t); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
			t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want the client to drop the TLS port before any CONNECT", exit, stdout, stderr, seen)
		}
	}
	// requireReached takes the client's output so a failure says why the client stopped; status is
	// its exit code or error.
	requireReached := func(t *testing.T, p *tlsAirlockStandIn, what, stdout, stderr string, status any) tlsAirlockSeen {
		t.Helper()
		seen := p.take(t)
		if !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || len(seen.calls) == 0 {
			t.Errorf("%s: TLS port %+v (client status %v, stdout %q, stderr %q); want one CONNECT %s:443 and a call at the origin", what, seen, status, stdout, stderr, origin)
		}
		return seen
	}
	clients := []struct {
		name, program string
		words         []string
		control       string
		wholeBundle   []string
	}{
		{"Go's net/http", self, []string{"env", tlsClientURLVar + "=https://" + origin + "/go", self, "-test.run=^TestAirlockTLSGoClientChild$", "-test.count=1"}, "SSL_CERT_FILE", nil},
		{"curl", "curl", []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}, "CURL_HOME",
			[]string{"sh", "-c", `exec curl -sS --max-time 30 --proxy-cacert "$CURL_CA_BUNDLE" https://` + origin + "/curl"}},
		{"git", "git", []string{"git", "ls-remote", "https://" + origin + "/x/y"}, "GIT_PROXY_SSL_CAINFO",
			[]string{"sh", "-c", `GIT_PROXY_SSL_CAINFO="$GIT_SSL_CAINFO" exec git ls-remote https://` + origin + "/x/y"}},
	}
	const keptCurlrc = `header = "X-Kept-From-Curlrc: yes"` + "\n"
	run := func(t *testing.T, more []string, unset string, command []string, curlrc string) (stdout, stderr string, exit int) {
		t.Helper()
		s := newCipherStandIn(t)
		s.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
			"DEMO": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{origin}},
		}, s.URL(), string(release.CertificatePEM()))
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte(curlrc), 0o600); err != nil {
			t.Fatal(err)
		}
		global := filepath.Join(t.TempDir(), "gitconfig")
		if err := os.WriteFile(global, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		parent := append([]string{"HOME=" + home, "XDG_RUNTIME_DIR=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + global, "GIT_TERMINAL_PROMPT=0"}, more...)
		words := append([]string{"DEMO", "--"}, command...)
		if unset != "" {
			words = slices.Concat([]string{"DEMO", "--", "env", "-u", unset}, command)
		}
		return s.runIsolated(t, binary, keyDir, "", parent, words...)
	}
	direct := func(p *tlsAirlockStandIn) []string { return []string{tlsURLVar + "=" + p.url()} }
	for _, c := range clients {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(c.program); err != nil {
				t.Skipf("the machine lacks %s: it is not on PATH: %v", c.name, err)
			}
			t.Run("reaches the origin through the TLS port", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, append(direct(p), "OMP_SESSION_ID=fixture-omp-session"), "", c.words, keptCurlrc)
				seen := p.take(t)
				if !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || len(seen.auths) != 1 {
					t.Fatalf("the TLS port was asked for %q with %d credentials (exit %d, stderr %q), want one authenticated CONNECT", seen.connects, len(seen.auths), exit, stderr)
				}
				encoded, basic := strings.CutPrefix(seen.auths[0], "Basic ")
				credential, err := base64.StdEncoding.DecodeString(encoded)
				user, password, paired := strings.Cut(string(credential), ":")
				if !basic || err != nil || !paired || password != capturePlaceholder(1) {
					t.Fatal("the CONNECT did not carry the grant's proxy password")
				}
				if len(seen.calls) != 1 || !strings.HasPrefix(seen.calls[0], "GET /") {
					t.Errorf("the origin took the calls %q (exit %d, stderr %q), want exactly one GET", seen.calls, exit, stderr)
				}
				requireAirlockCaller(t, user, "fixture-omp-session")
				if c.program != "git" && (exit != 0 || !strings.Contains(stdout, "reached-origin\n")) {
					t.Errorf("exit %d, stdout %q, stderr %q; want the origin's answer", exit, stdout, stderr)
				}
				if c.program == "curl" && len(seen.kept) != 0 {
					t.Errorf("curl sent the header of the command's own curlrc %q, want the command's curlrc unread", seen.kept)
				}
			})
			t.Run("the control: refused where a root neither the release nor the command trusts signed the TLS port", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", c.words, keptCurlrc)
				requireDropped(t, p, stdout, stderr, exit)
			})
			if c.wholeBundle != nil {
				commandTrusts := func(p *tlsAirlockStandIn) []string {
					return append(direct(p), "SSL_CERT_FILE="+otherRoots, "CURL_CA_BUNDLE="+otherRoots, "GIT_SSL_CAINFO="+otherRoots)
				}
				t.Run("refused where a root the command trusts, which the release does not carry, signed the TLS port", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, other, release, origin)
					stdout, stderr, exit := run(t, commandTrusts(p), "", c.words, keptCurlrc)
					requireDropped(t, p, stdout, stderr, exit)
				})
				t.Run("the control: the same port is reached where the run's whole bundle verifies the proxy, as up to 56c17c70", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, other, release, origin)
					stdout, stderr, exit := run(t, commandTrusts(p), "", c.wholeBundle, keptCurlrc)
					requireReached(t, p, c.name+" with the bundle as its proxy trust", stdout, stderr, exit)
				})
			}
			t.Run("the control: without "+c.control+" the TLS port is not trusted", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, direct(p), c.control, c.words, keptCurlrc)
				requireDropped(t, p, stdout, stderr, exit)
			})
			t.Run("the control: without "+tlsURLVar+" the release's URL is used", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, nil, "", c.words, keptCurlrc)
				if seen := p.take(t); seen.dropped != 0 || len(seen.connects) != 0 || exit == 0 || strings.Contains(stdout, "reached-origin") {
					t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want nothing at the TLS port", exit, stdout, stderr, seen)
				}
			})
		})
	}
	t.Run("curl keeps the airlock's trust whatever the command's curlrc holds", func(t *testing.T) {
		t.Parallel()
		for _, program := range []string{"curl", "openssl"} {
			if _, err := exec.LookPath(program); err != nil {
				t.Skipf("the machine lacks %s: it is not on PATH: %v", program, err)
			}
		}
		widens := "proxy-capath = " + curlQuoted(hashedCADirectory(t, other.CertificatePEM())) + "\n" + keptCurlrc
		command := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		for _, row := range []struct {
			name, curlrc string
			refused      bool
		}{
			{"an unknown option after it", widens + "no-such-option\n", true},
			{"an option without its value after it", widens + "user-agent\n", true},
			{"an option with a value it takes none of after it", widens + "verbose yes\n", true},
			{"an unterminated quote after it", widens + `user-agent = "never closed`, false},
			{"proxy-insecure", keptCurlrc + "proxy-insecure\n", false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				t.Run("the control: curl alone reads the curlrc, runs on, and reaches a port its own trust lets through", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, other, release, origin)
					home := t.TempDir()
					if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte(row.curlrc), 0o600); err != nil {
						t.Fatal(err)
					}
					stdout, stderr, err := curlAlone(t, p, home)
					seen := requireReached(t, p, "curl alone", stdout, stderr, err)
					// curl wraps a long warning and starts each continuation with "curl: ",
					// which can split the file name, so match the warning unwrapped.
					warned := strings.Contains(strings.ReplaceAll(stderr, "\ncurl: ", ""), ".curlrc:")
					if err != nil || stdout != "reached-origin\n" || !slices.Equal(seen.kept, []string{"yes"}) || row.refused != warned {
						t.Errorf("curl alone: %v, stdout %q, stderr %q, header %q; want the origin's answer, the curlrc's header, and a line naming the curlrc %v", err, stdout, stderr, seen.kept, row.refused)
					}
				})
				t.Run("under agent-secrets, dropped where that trust alone lets the port through", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, other, release, origin)
					stdout, stderr, exit := run(t, direct(p), "", command, row.curlrc)
					requireDropped(t, p, stdout, stderr, exit)
				})
				t.Run("under agent-secrets, reached where the release's authority signed the port", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, release, release, origin)
					stdout, stderr, exit := run(t, direct(p), "", command, row.curlrc)
					if seen := requireReached(t, p, "curl under agent-secrets", stdout, stderr, exit); exit != 0 || stdout != "reached-origin\n" || len(seen.kept) != 0 {
						t.Errorf("exit %d, stdout %q, stderr %q, header %q; want the origin's answer and the command's curlrc unread", exit, stdout, stderr, seen.kept)
					}
				})
			})
		}
	})
	t.Run("curl trusts the TLS port by the airlock's roots, not a proxy-cacert of the command's own curlrc", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("curl"); err != nil {
			t.Skipf("the machine lacks curl: it is not on PATH: %v", err)
		}
		own := "proxy-cacert = " + curlQuoted(otherRoots) + "\n" + keptCurlrc
		command := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		t.Run("a port the release's authority signed", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, release, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", command, own)
			if seen := requireReached(t, p, "curl under agent-secrets", stdout, stderr, exit); exit != 0 || !strings.Contains(stdout, "reached-origin\n") || len(seen.kept) != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q, header %q; want the origin's answer and the command's curlrc unread", exit, stdout, stderr, seen.kept)
			}
		})
		t.Run("a port the authority the command's curlrc names signed", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, other, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", command, own)
			requireDropped(t, p, stdout, stderr, exit)
		})
	})
	t.Run("CA directories", func(t *testing.T) {
		t.Parallel()
		for _, program := range []string{"curl", "git", "openssl"} {
			if _, err := exec.LookPath(program); err != nil {
				t.Skipf("the machine lacks %s: it is not on PATH: %v", program, err)
			}
		}
		otherDir, emptyDir := hashedCADirectory(t, other.CertificatePEM()), t.TempDir()
		curl := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		git := []string{"git", "ls-remote", "https://" + origin + "/x/y"}
		capathCurlrc := "capath = " + curlQuoted(otherDir) + "\n" + keptCurlrc
		t.Run("curl refuses a port signed by a root in a capath of the command's curlrc", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, other, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", curl, capathCurlrc)
			requireDropped(t, p, stdout, stderr, exit)
		})
		t.Run("the control: curl alone, given the release's roots as proxy-cacert, trusts that port through the capath", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, other, release, origin)
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte(capathCurlrc), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := curlAlone(t, p, home)
			if err != nil || stdout != "reached-origin\n" {
				t.Errorf("curl alone: %v, stdout %q, stderr %q; want the origin's answer", err, stdout, stderr)
			}
			requireReached(t, p, "curl alone", stdout, stderr, err)
		})
		t.Run("the machine's CA directory", func(t *testing.T) {
			machine := func(dir string, command ...string) []string {
				return slices.Concat([]string{"bwrap", "--dev-bind", "/", "/", "--bind", dir, "/etc/ssl/certs", "--"}, command)
			}
			refuse := t.Skipf
			if os.Getenv("LEGION_TEST_BWRAP") != "" {
				refuse = t.Fatalf
			}
			if _, err := exec.LookPath("bwrap"); err != nil {
				refuse("the machine lacks bwrap: it is not on PATH, so no row can give a command its own /etc/ssl/certs: %v", err)
			}
			if out, err := exec.Command("bwrap", "--dev-bind", "/", "/", "--bind", emptyDir, "/etc/ssl/certs", "--", "true").CombinedOutput(); err != nil {
				refuse("the machine lacks a bwrap that can bind a directory over /etc/ssl/certs: %v: %s", err, out)
			}
			t.Run("curl refuses a port signed by a root in the machine's CA directory", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", machine(otherDir, curl...), keptCurlrc)
				requireDropped(t, p, stdout, stderr, exit)
			})
			t.Run("the control: curl alone, given the release's roots as proxy-cacert, trusts that port through the machine's CA directory", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, err := curlAlone(t, p, t.TempDir(), machine(otherDir)...)
				if err != nil || stdout != "reached-origin\n" {
					t.Errorf("curl alone: %v, stdout %q, stderr %q; want the origin's answer", err, stdout, stderr)
				}
				requireReached(t, p, "curl alone", stdout, stderr, err)
			})
			t.Run("the control: curl reaches a port the release's authority signed under the same bwrap", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", machine(otherDir, curl...), keptCurlrc)
				if exit != 0 || stdout != "reached-origin\n" {
					t.Errorf("exit %d, stdout %q, stderr %q; want the origin's answer", exit, stdout, stderr)
				}
				requireReached(t, p, "curl under agent-secrets", stdout, stderr, exit)
			})
			t.Run("the limit, not the trust rule: git trusts a port signed by a root in the machine's CA directory", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", machine(otherDir, git...), keptCurlrc)
				requireReached(t, p, "git under agent-secrets", stdout, stderr, exit)
			})
			t.Run("the control of the limit: git refuses the same port with the machine's CA directory empty", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", machine(emptyDir, git...), keptCurlrc)
				requireDropped(t, p, stdout, stderr, exit)
			})
		})
	})
	t.Run("a value that is no https origin refuses the release", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
			"DEMO": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{origin}},
		}, "http://airlock.broker.example:3128", string(release.CertificatePEM()))
		runtime := t.TempDir()
		stdout, stderr, exit := s.runIsolated(t, binary, keyDir, "", []string{"XDG_RUNTIME_DIR=" + runtime, tlsURLVar + "=http://localhost:8443"}, slices.Concat([]string{"DEMO"}, childCommand)...)
		if exit != 2 || stdout != "" || !strings.Contains(stderr, tlsURLVar) || strings.Contains(stderr, "localhost:8443") {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, the command not run, and a refusal that names %s and not its value", exit, stdout, stderr, tlsURLVar)
		}
		if requests, releases := s.requests(), s.releases(); requests != 1 || releases != 1 {
			t.Errorf("the stand-in took %d POST /v1/requests and %d releases (calls %q), want one of each", requests, releases, s.callLog())
		}
		requireNothingInTheAirlockRoot(t, runtime)
	})
}

func (s *cipherStandIn) requirePodProof(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var response, airlock map[string]json.RawMessage
	if err := json.Unmarshal(s.release, &response); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(response["airlock"], &airlock); err != nil {
		t.Fatal(err)
	}
	airlock["require_pod_proof"] = json.RawMessage("true")
	response["airlock"] = mustJSON(t, airlock)
	s.release = mustJSON(t, response)
}

func TestManagedAndOrdinaryCommandsUseAirlockTLS(t *testing.T) {
	t.Parallel()
	const origin = "origin.example.com"
	const current = "live-fixture-pod-proof"
	const replaced = "replaced-fixture-pod-proof"
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	authority, err := proxyrulestest.NewAuthority("fixture airlock")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name, expectedProof, projectedProof string
		wantOrigin                          bool
	}{
		{"replaced proof reaches CONNECT but refuses delivery", current, replaced, false},
		{"managed command delivers from the bound origin", current, current, true},
		{"ordinary command still uses the placeholder", "", current, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			proxy := newTLSAirlockWithPodProof(t, authority, authority, origin, scenario.expectedProof)
			broker := newCipherStandIn(t)
			broker.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
				"DEMO": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{origin}},
			}, proxy.url(), string(authority.CertificatePEM()))
			if scenario.expectedProof != "" {
				broker.requirePodProof(t)
			}
			tokenFile := filepath.Join(t.TempDir(), "projected-token")
			if err := os.WriteFile(tokenFile, []byte(scenario.projectedProof), 0600); err != nil {
				t.Fatal(err)
			}
			parent := []string{
				"HOME=" + t.TempDir(), "XDG_RUNTIME_DIR=" + t.TempDir(), tlsURLVar + "=" + proxy.url(),
				"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE=" + tokenFile,
			}
			stdout, stderr, exit := broker.runIsolated(t, binary, keyDir, "", parent, "DEMO", "--", "env",
				tlsClientURLVar+"=https://"+origin+"/go", self, "-test.run=^TestAirlockTLSGoClientChild$", "-test.count=1")
			seen := proxy.take(t)
			if !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || len(seen.auths) != 1 {
				t.Fatalf("TLS ingress saw %q and %d credentials (exit %d, stderr %q); want one authenticated CONNECT", seen.connects, len(seen.auths), exit, stderr)
			}
			encoded, basic := strings.CutPrefix(seen.auths[0], "Basic ")
			credential, err := base64.StdEncoding.DecodeString(encoded)
			_, password, paired := strings.Cut(string(credential), ":")
			if !basic || err != nil || !paired || password != capturePlaceholder(1) {
				t.Fatal("TLS ingress did not receive the release's proxy placeholder")
			}
			var wantProof []string
			if scenario.expectedProof != "" {
				wantProof = []string{scenario.projectedProof}
			}
			if !slices.Equal(seen.podProofs, wantProof) || len(seen.originPodProofs) != 0 {
				t.Fatal("projected proof was missing from managed CONNECT or appeared outside it")
			}
			if scenario.wantOrigin {
				if exit != 0 || !strings.Contains(stdout, "reached-origin\n") || !slices.Equal(seen.calls, []string{"GET /go"}) {
					t.Fatalf("command exit %d, stdout %q, stderr %q, origin calls %q; want one delivered response", exit, stdout, stderr, seen.calls)
				}
			} else if exit == 0 || strings.Contains(stdout, "reached-origin\n") || len(seen.calls) != 0 {
				t.Fatalf("command exit %d, stdout %q, stderr %q, origin calls %q; want refusal before delivery", exit, stdout, stderr, seen.calls)
			}
		})
	}
}

func TestManagedAirlockRelayReadsCurrentPodProof(t *testing.T) {
	const proofHeader = "Cipher-Managed-Pod-Token"
	tokenFile := filepath.Join(t.TempDir(), "projected-token")
	writeToken := func(token string) {
		t.Helper()
		if err := os.WriteFile(tokenFile, []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "kubernetes")
	t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", tokenFile)
	writeToken("first-fixture-token")
	calls := make(chan string, 3)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Header.Get(proofHeader)
		if r.Method != http.MethodConnect || r.Host != "api.example.com:443" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, stream, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\nfixture")
		_ = stream.Flush()
	}))
	t.Cleanup(upstream.Close)
	release := tlsTestRelease()
	release.CACertificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}))
	address, closeRelay, err := managedAirlockRelay(context.Background(), releasedEnv{
		tlsProxy: strings.TrimPrefix(upstream.URL, "https://"),
	}, release)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeRelay)
	relay, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	connect := func(auth string, status int) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", relay.Host, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		request := &http.Request{
			Method: http.MethodConnect, URL: &url.URL{Opaque: "api.example.com:443"}, Host: "api.example.com:443",
			Header: make(http.Header),
		}
		request.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(auth)))
		request.Header.Set(proofHeader, "untrusted-client-header")
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		response, err := http.ReadResponse(reader, request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status {
			t.Fatalf("CONNECT status %d, want %d", response.StatusCode, status)
		}
		if status == http.StatusOK {
			data := make([]byte, len("fixture"))
			if _, err := io.ReadFull(reader, data); err != nil || string(data) != "fixture" {
				t.Fatalf("CONNECT data %q, err %v, want fixture", data, err)
			}
		}
	}
	connect("cipher:wrong-password", http.StatusProxyAuthRequired)
	select {
	case <-calls:
		t.Fatal("a CONNECT with the wrong local credential reached the TLS proxy")
	default:
	}
	password, _ := relay.User.Password()
	connect(relay.User.Username()+":"+password, http.StatusOK)
	if got := <-calls; got != "first-fixture-token" {
		t.Fatal("the TLS proxy did not receive the first projected proof")
	}
	writeToken("rotated-fixture-token")
	connect(relay.User.Username()+":"+password, http.StatusOK)
	if got := <-calls; got != "rotated-fixture-token" {
		t.Fatal("the TLS proxy did not receive the rotated projected proof")
	}
}
