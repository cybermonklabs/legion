package main

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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

//nolint:paralleltest // swaps passwdHome
func TestTheTLSPortsCurlrcReadsTheOneCurlWouldRead(t *testing.T) {
	passwd := t.TempDir()
	original := passwdHome
	passwdHome = func() string { return passwd }
	t.Cleanup(func() { passwdHome = original })
	file := func(t *testing.T, dir, name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("header = "+curlQuoted(curlrcHeader+": "+path)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	curl, curlErr := exec.LookPath("curl")
	readBy := newCurlrcReader(t)
	for _, row := range []struct {
		name string
		plan func(t *testing.T, curlHome, xdg, home string) (environ []string, read string)
	}{
		{"none at all", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return []string{"HOME=" + home}, ""
		}},
		{"HOME's .curlrc", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return []string{"HOME=" + home}, file(t, home, ".curlrc")
		}},
		{"CURL_HOME's .curlrc over HOME's", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".curlrc")
			return []string{"HOME=" + home, "CURL_HOME=" + curlHome}, file(t, curlHome, ".curlrc")
		}},
		{"XDG_CONFIG_HOME's curlrc over HOME's", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".curlrc")
			return []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg}, file(t, xdg, "curlrc")
		}},
		{"HOME's .config/curlrc where XDG_CONFIG_HOME and CURL_HOME are unset", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return []string{"HOME=" + home}, file(t, home, ".config/curlrc")
		}},
		{"CURL_HOME's .config/curlrc before HOME's", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".config/curlrc")
			return []string{"HOME=" + home, "CURL_HOME=" + curlHome}, file(t, curlHome, ".config/curlrc")
		}},
		{"no HOME's .config/curlrc where CURL_HOME is set", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".config/curlrc")
			return []string{"HOME=" + home, "CURL_HOME=" + curlHome}, ""
		}},
		{"no .config/curlrc where XDG_CONFIG_HOME is set", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".config/curlrc")
			return []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg}, ""
		}},
		{"a path curl quotes", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			quoted := filepath.Join(home, `a "quoted\ home`)
			return []string{"HOME=" + quoted}, file(t, quoted, ".curlrc")
		}},
		{"the password database's home where HOME is unset", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			return nil, file(t, passwd, ".curlrc")
		}},
		{"the password database's home past HOME's .config/curlrc where CURL_HOME is set", func(t *testing.T, curlHome, xdg, home string) ([]string, string) {
			file(t, home, ".config/curlrc")
			return []string{"HOME=" + home, "CURL_HOME=" + curlHome}, file(t, passwd, ".curlrc")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Cleanup(func() { _ = os.Remove(filepath.Join(passwd, ".curlrc")) })
			environ, read := row.plan(t, t.TempDir(), t.TempDir(), t.TempDir())
			environ = append(environ, "XDG_RUNTIME_DIR="+t.TempDir(), tlsURLVar+"="+tlsTestOrigin)
			_, files := tlsTestChild(t, environ, tlsTestRelease())
			want := proxyTrustLines(files)
			if read != "" {
				want += `config = "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(read) + `"` + "\n" + want
			}
			if curlrc, ok := curlrcOf(t, files); !ok || curlrc != want {
				t.Errorf("the curlrc holds %q (written %v), want %q", curlrc, ok, want)
			}
			if curlErr != nil || strings.HasPrefix(read, passwd) {
				return
			}
			if alone := readBy(t, curl, environ); alone != read {
				t.Errorf("the control: curl alone read the curlrc %q, want %q", alone, read)
			}
			if wrapped := readBy(t, curl, append(withoutSetting(environ, curlHomeVar), curlHomeVar+"="+filepath.Dir(files.curlrc))); wrapped != read {
				t.Errorf("curl under the run's CURL_HOME read the curlrc %q, want %q, the one curl alone reads", wrapped, read)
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
	tunnels *tunnelStandIn
	origin  tls.Certificate

	mu   sync.Mutex
	seen tlsAirlockSeen
}

type tlsAirlockSeen struct {
	dropped                      int
	connects, auths, calls, kept []string
}

func (s tlsAirlockSeen) droppedBeforeAnyCONNECT() bool {
	return s.dropped > 0 && len(s.connects) == 0 && len(s.calls) == 0
}

func newTLSAirlockStandIn(t *testing.T, proxySigner, originSigner *proxyrulestest.Authority, originHost string) *tlsAirlockStandIn {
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
	p := &tlsAirlockStandIn{tunnels: newTunnelStandIn(listener), origin: *origin}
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
	}
	p.mu.Unlock()
	switch {
	case err != nil:
	case request.Method != http.MethodConnect:
		refuseTunnel(conn)
	default:
		tunnelTo(conn, reader, p.origin, func(request *http.Request) string {
			p.mu.Lock()
			p.seen.calls = append(p.seen.calls, request.Method+" "+request.RequestURI)
			if kept := request.Header.Get("X-Kept-From-Curlrc"); kept != "" {
				p.seen.kept = append(p.seen.kept, kept)
			}
			p.mu.Unlock()
			return "HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\nreached-origin\n"
		})
	}
}

func (p *tlsAirlockStandIn) take() tlsAirlockSeen {
	p.tunnels.settle()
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
	otherRoots := filepath.Join(t.TempDir(), "other-roots.pem")
	if err := os.WriteFile(otherRoots, other.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	clients := []struct {
		name, program    string
		words            []string
		control          string
		airlockRootsOnly bool
	}{
		{"Go's net/http", self, []string{"env", tlsClientURLVar + "=https://" + origin + "/go", self, "-test.run=^TestAirlockTLSGoClientChild$", "-test.count=1"}, "SSL_CERT_FILE", false},
		{"curl", "curl", []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}, "CURL_HOME", true},
		{"git", "git", []string{"git", "ls-remote", "https://" + origin + "/x/y"}, "GIT_PROXY_SSL_CAINFO", true},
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
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("agent-secrets:"+capturePlaceholder(1)))
	for _, c := range clients {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(c.program); err != nil {
				t.Skipf("%s is not on PATH: %v", c.program, err)
			}
			t.Run("reaches the origin through the TLS port", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", c.words, keptCurlrc)
				seen := p.take()
				if !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || !slices.Equal(seen.auths, []string{wantAuth}) {
					t.Errorf("the TLS port was asked for %q with %d credentials (exit %d, stderr %q), want one CONNECT %s:443 with the release's proxy password", seen.connects, len(seen.auths), exit, stderr, origin)
				}
				if len(seen.calls) == 0 || !strings.HasPrefix(seen.calls[0], "GET /") {
					t.Errorf("the origin took the calls %q (exit %d, stderr %q), want a GET", seen.calls, exit, stderr)
				}
				if c.program != "git" && (exit != 0 || !strings.Contains(stdout, "reached-origin\n")) {
					t.Errorf("exit %d, stdout %q, stderr %q; want the origin's answer", exit, stdout, stderr)
				}
				if c.program == "curl" && !slices.Equal(seen.kept, []string{"yes"}) {
					t.Errorf("curl sent the header of the command's own curlrc %q, want it once", seen.kept)
				}
			})
			t.Run("the control: refused where a root neither the release nor the command trusts signed the TLS port", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", c.words, keptCurlrc)
				if seen := p.take(); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
					t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want the client to dial the TLS port and drop it before any CONNECT", exit, stdout, stderr, seen)
				}
			})
			if c.airlockRootsOnly {
				t.Run("refused where a root the command trusts, which the release does not carry, signed the TLS port", func(t *testing.T) {
					p := newTLSAirlockStandIn(t, other, release, origin)
					trusted := append(direct(p), "SSL_CERT_FILE="+otherRoots, "CURL_CA_BUNDLE="+otherRoots, "GIT_SSL_CAINFO="+otherRoots)
					stdout, stderr, exit := run(t, trusted, "", c.words, keptCurlrc)
					if seen := p.take(); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
						t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want the client to trust the TLS port by the release's roots alone and drop it before any CONNECT", exit, stdout, stderr, seen)
					}
				})
			}
			t.Run("the control: without "+c.control+" the TLS port is not trusted", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, direct(p), c.control, c.words, keptCurlrc)
				if seen := p.take(); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
					t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want the client to dial the TLS port and drop it before any CONNECT", exit, stdout, stderr, seen)
				}
			})
			t.Run("the control: without "+tlsURLVar+" the release's URL is used", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, nil, "", c.words, keptCurlrc)
				if seen := p.take(); seen.dropped != 0 || len(seen.connects) != 0 || exit == 0 || strings.Contains(stdout, "reached-origin") {
					t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want nothing at the TLS port", exit, stdout, stderr, seen)
				}
			})
		})
	}
	t.Run("curl reaches the origin past a line of the command's curlrc that curl refuses", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("curl"); err != nil {
			t.Skipf("curl is not on PATH: %v", err)
		}
		refused := keptCurlrc + "no-such-option\n"
		command := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		t.Run("under agent-secrets", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, release, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", command, refused)
			seen := p.take()
			if exit != 0 || !strings.Contains(stdout, "reached-origin\n") || !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) {
				t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want one CONNECT %s:443 and the origin's answer", exit, stdout, stderr, seen, origin)
			}
			if !slices.Equal(seen.kept, []string{"yes"}) {
				t.Errorf("curl sent the header of the command's own curlrc %q, want it once", seen.kept)
			}
		})
		t.Run("the control: curl alone reads the same curlrc, warns of the line and runs on", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, release, release, origin)
			home, roots := t.TempDir(), filepath.Join(t.TempDir(), "roots.pem")
			if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte(refused), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(roots, release.CertificatePEM(), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("curl", "-sS", "--max-time", "30", "--proxy", p.url(), "--proxy-cacert", roots, "--cacert", roots, "https://"+origin+"/curl")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			seen := p.take()
			if err != nil || stdout.String() != "reached-origin\n" || !slices.Equal(seen.kept, []string{"yes"}) || !strings.Contains(stderr.String(), "no-such-option") {
				t.Errorf("curl alone: %v, stdout %q, stderr %q, TLS port %+v; want a warning naming no-such-option, the header and the origin's answer", err, stdout.String(), stderr.String(), seen)
			}
		})
	})
	t.Run("curl trusts the TLS port by the airlock's roots over a proxy-cacert of the command's own curlrc", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("curl"); err != nil {
			t.Skipf("curl is not on PATH: %v", err)
		}
		own := "proxy-cacert = " + curlQuoted(otherRoots) + "\n" + keptCurlrc
		command := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		t.Run("a port the release's authority signed", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, release, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", command, own)
			seen := p.take()
			if exit != 0 || !strings.Contains(stdout, "reached-origin\n") || !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || !slices.Equal(seen.kept, []string{"yes"}) {
				t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want one CONNECT %s:443, the curlrc's header and the origin's answer", exit, stdout, stderr, seen, origin)
			}
		})
		t.Run("a port the authority the command's curlrc names signed", func(t *testing.T) {
			p := newTLSAirlockStandIn(t, other, release, origin)
			stdout, stderr, exit := run(t, direct(p), "", command, own)
			if seen := p.take(); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
				t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want curl to drop the TLS port before any CONNECT", exit, stdout, stderr, seen)
			}
		})
	})
	t.Run("CA directories", func(t *testing.T) {
		t.Parallel()
		for _, program := range []string{"curl", "git", "openssl"} {
			if _, err := exec.LookPath(program); err != nil {
				t.Skipf("%s is not on PATH: %v", program, err)
			}
		}
		releaseRoots := filepath.Join(t.TempDir(), "release-roots.pem")
		if err := os.WriteFile(releaseRoots, release.CertificatePEM(), 0o600); err != nil {
			t.Fatal(err)
		}
		otherDir, emptyDir := hashedCADirectory(t, other.CertificatePEM()), t.TempDir()
		curl := []string{"curl", "-sS", "--max-time", "30", "https://" + origin + "/curl"}
		git := []string{"git", "ls-remote", "https://" + origin + "/x/y"}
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
			if seen := p.take(); !seen.droppedBeforeAnyCONNECT() || exit == 0 || strings.Contains(stdout, "reached-origin") {
				t.Errorf("exit %d, stdout %q, stderr %q, TLS port %+v; want the client to drop the TLS port before any CONNECT", exit, stdout, stderr, seen)
			}
		}
		requireReached := func(t *testing.T, p *tlsAirlockStandIn, what string) {
			t.Helper()
			if seen := p.take(); !slices.Equal(seen.connects, []string{"CONNECT " + origin + ":443"}) || len(seen.calls) == 0 {
				t.Errorf("%s: TLS port %+v; want one CONNECT %s:443 and a call at the origin", what, seen, origin)
			}
		}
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
			requireReached(t, p, "curl alone")
		})
		t.Run("the machine's CA directory", func(t *testing.T) {
			machine := func(dir string, command ...string) []string {
				return slices.Concat([]string{"bwrap", "--dev-bind", "/", "/", "--bind", dir, "/etc/ssl/certs", "--"}, command)
			}
			if _, err := exec.LookPath("bwrap"); err != nil {
				t.Skipf("bwrap is not on PATH, so no row can give a command its own /etc/ssl/certs: %v", err)
			}
			if out, err := exec.Command("bwrap", "--dev-bind", "/", "/", "--bind", emptyDir, "/etc/ssl/certs", "--", "true").CombinedOutput(); err != nil {
				t.Skipf("bwrap cannot bind a directory over /etc/ssl/certs here: %v: %s", err, out)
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
				requireReached(t, p, "curl alone")
			})
			t.Run("the control: curl reaches a port the release's authority signed under the same bwrap", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, release, release, origin)
				stdout, stderr, exit := run(t, direct(p), "", machine(otherDir, curl...), keptCurlrc)
				if exit != 0 || stdout != "reached-origin\n" {
					t.Errorf("exit %d, stdout %q, stderr %q; want the origin's answer", exit, stdout, stderr)
				}
				requireReached(t, p, "curl under agent-secrets")
			})
			t.Run("the limit, not the trust rule: git trusts a port signed by a root in the machine's CA directory", func(t *testing.T) {
				p := newTLSAirlockStandIn(t, other, release, origin)
				run(t, direct(p), "", machine(otherDir, git...), keptCurlrc)
				requireReached(t, p, "git under agent-secrets")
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
