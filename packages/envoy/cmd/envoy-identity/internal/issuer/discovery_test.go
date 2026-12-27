package issuer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func discoveryPath(t *testing.T, name string) string {
	t.Helper()
	var path string
	testtmp.WithoutAccepting(t, name, "", func(candidate string) error {
		dir, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return err
		}
		path = filepath.Join(dir, name)
		if len(path) > testtmp.MaxSocketPath {
			return fmt.Errorf("canonical socket path is %d bytes, past %d", len(path), testtmp.MaxSocketPath)
		}
		_, err = discoverySocketDirectory(filepath.Join(dir, "probe.sock"))
		return err
	})
	return path
}

func discoveryClient(t *testing.T, socket string) *http.Client {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func discoveryRead(t *testing.T, client *http.Client, url string, value any) []byte {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d %q, want 200", url, res.StatusCode, body)
	}
	if err := json.Unmarshal(body, value); err != nil {
		t.Fatalf("GET %s answered %q: %v", url, body, err)
	}
	return body
}

func TestDiscoverySocketServesOnlyPublicDiscoveryAndJWKS(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	socket := discoveryPath(t, "discovery.sock")
	if err := os.Chmod(filepath.Dir(socket), os.ModeSetgid|0o750); err != nil {
		t.Fatal(err)
	}
	sessions := testtmp.Socket(t, "sessions.sock")
	file := filepath.Join(t.TempDir(), "token")
	args := append([]string{"--discovery-socket", socket, "--token", natsAudience + "=" + listenerAccount + "=" + file}, sessionArgs(sessions, broker.URL)...)
	r := start(t, c, args...)
	client := discoveryClient(t, socket)
	var discovery struct {
		Issuer string `json:"issuer"`
		JWKS   string `json:"jwks_uri"`
	}
	unixDiscovery := discoveryRead(t, client, r.url+"/.well-known/openid-configuration", &discovery)
	if discovery.Issuer != r.url || discovery.JWKS != r.url+"/openid/v1/jwks" {
		t.Fatalf("discovery = %+v, want unchanged issuer %s and its JWKS URL", discovery, r.url)
	}
	var tcpDiscovery map[string]any
	if body := discoveryRead(t, http.DefaultClient, r.url+"/.well-known/openid-configuration", &tcpDiscovery); !bytes.Equal(body, unixDiscovery) {
		t.Fatalf("TCP discovery %s differs from Unix discovery %s", body, unixDiscovery)
	}
	var keys jose.JSONWebKeySet
	unixKeys := discoveryRead(t, client, discovery.JWKS, &keys)
	if len(keys.Keys) != 1 || !keys.Keys[0].Valid() || !keys.Keys[0].IsPublic() {
		t.Fatalf("JWKS = %+v, want one valid public key", keys)
	}
	var tcpKeys jose.JSONWebKeySet
	if body := discoveryRead(t, http.DefaultClient, r.url+"/openid/v1/jwks", &tcpKeys); !bytes.Equal(body, unixKeys) {
		t.Fatalf("TCP JWKS %s differs from Unix JWKS %s", body, unixKeys)
	}
	token := awaitToken(t, file)
	parsed, err := jose.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := parsed.Verify(keys.Keys[0].Key)
	if err != nil {
		t.Fatalf("the socket's public key cannot verify the service token: %v", err)
	}
	var service struct {
		Issuer  string `json:"iss"`
		Subject string `json:"sub"`
	}
	if err := json.Unmarshal(claims, &service); err != nil || service.Issuer != r.url || service.Subject != listenerAccount {
		t.Fatalf("service claims = %+v (%v), want unchanged issuer and account", service, err)
	}
	for _, path := range []string{"/v1/session-token", "/v1/oauth/exchange/pod-sessions", "/unrelated"} {
		res, err := client.Post(r.url+path, "application/json", strings.NewReader(`{"session":"ses-alpha","thumbprint":"`+thumbprint+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s on discovery socket answered %d %q, want 404", path, res.StatusCode, body)
		}
	}
	if seen := broker.registrations(); len(seen) != 0 {
		t.Fatalf("public socket requests registered sessions: %+v", seen)
	}
	status, answer, body := ask(t, sessions, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint})
	if status != http.StatusOK || answer.Token == "" {
		t.Fatalf("the separate session socket answered %d %q, want the session token", status, body)
	}
	if _, err := provider(t, r.url, c).PodVerifier([]string{exchangeAudience}).Verify(context.Background(), answer.Token); err != nil {
		t.Fatalf("the existing TCP verifier refused the session token: %v", err)
	}
	info, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o660 {
		t.Fatalf("discovery socket = %v, owner %+v, want this uid's socket of mode 0660", info.Mode(), owner)
	}
}

func TestDiscoverySocketReplacementKeepsItsDirectoryAndCleansUpOnShutdown(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	sessions := testtmp.Socket(t, "sessions.sock")
	socket := discoveryPath(t, "discovery.sock")
	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()
	directory, err := os.Open(filepath.Dir(socket))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	held, err := directory.Stat()
	if err != nil {
		t.Fatal(err)
	}
	client := discoveryClient(t, socket)
	for range 2 {
		r := start(t, c, append([]string{"--discovery-socket", socket}, sessionArgs(sessions, broker.URL)...)...)
		var discovery map[string]any
		discoveryRead(t, client, r.url+"/.well-known/openid-configuration", &discovery)
		if code := r.stop(); code != 0 {
			t.Fatalf("cancellation exited %d, want 0:\n%s", code, r.stderr.String())
		}
		if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shutdown left its socket behind: %v", err)
		}
		if _, err := os.Lstat(sessions); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shutdown left the session socket behind: %v", err)
		}
		current, err := os.Stat(filepath.Dir(socket))
		if err != nil || !os.SameFile(held, current) {
			t.Fatalf("restart replaced the mounted directory: %v", err)
		}
		if conn, err := net.DialTimeout("tcp", strings.TrimPrefix(r.url, "http://"), time.Second); err == nil {
			_ = conn.Close()
			t.Fatal("TCP discovery is still listening after cancellation")
		}
	}
	if res, err := client.Get("http://issuer/.well-known/openid-configuration"); err == nil {
		_ = res.Body.Close()
		t.Fatal("discovery still answers after shutdown")
	}
}

func TestDiscoverySocketRefusesUnsafePathsWithoutReplacingEntries(t *testing.T) {
	c := clocktest.New(time.Now())
	for _, path := range []string{"", "relative.sock"} {
		if code, stderr := refused(t, c, "--discovery-socket="+path); code != exitUsage || !strings.Contains(stderr, "absolute path") {
			t.Errorf("discovery path %q exited %d, want absolute-path usage refusal:\n%s", path, code, stderr)
		}
	}
	t.Run("foreign-parent", func(t *testing.T) {
		path := discoveryPath(t, "discovery.sock")
		if os.Geteuid() == 0 {
			if err := os.Chown(filepath.Dir(path), 1, -1); err != nil {
				t.Fatal(err)
			}
		} else {
			path = filepath.Join(string(filepath.Separator), filepath.Base(filepath.Dir(path))+"-discovery.sock")
		}
		if code, stderr := refused(t, c, "--discovery-socket", path); code != 1 || !strings.Contains(stderr, "owned by issuer uid") {
			t.Fatalf("another uid's discovery directory exited %d, want ownership refusal:\n%s", code, stderr)
		}
	})
	for _, kind := range []string{"file", "symlink", "directory", "writable-parent", "writable-ancestor", "symlink-parent", "missing-parent"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Dir(filepath.Dir(discoveryPath(t, "parent/discovery.sock")))
			parent := filepath.Join(dir, "parent")
			if err := os.Mkdir(parent, 0o750); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(parent, "discovery.sock")
			target := filepath.Join(dir, "untouched")
			if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "file":
				if err := os.WriteFile(socket, []byte("keep me"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(target, socket); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(socket, 0o700); err != nil {
					t.Fatal(err)
				}
			case "writable-parent":
				if err := os.Chmod(parent, 0o770); err != nil {
					t.Fatal(err)
				}
			case "writable-ancestor":
				if err := os.Chmod(dir, 0o777); err != nil {
					t.Fatal(err)
				}
			case "symlink-parent":
				alias := filepath.Join(dir, "alias")
				if err := os.Symlink(parent, alias); err != nil {
					t.Fatal(err)
				}
				socket = filepath.Join(alias, "discovery.sock")
			case "missing-parent":
				socket = filepath.Join(parent, "missing", "discovery.sock")
			}
			before, beforeErr := os.Lstat(socket)
			if code, stderr := refused(t, c, "--discovery-socket", socket); code != 1 {
				t.Fatalf("unsafe discovery path exited %d, want 1:\n%s", code, stderr)
			}
			after, afterErr := os.Lstat(socket)
			if beforeErr == nil && (afterErr != nil || !os.SameFile(before, after)) {
				t.Fatalf("refusal replaced the entry: %v", afterErr)
			}
			if errors.Is(beforeErr, os.ErrNotExist) && !errors.Is(afterErr, os.ErrNotExist) {
				t.Fatalf("refusal created an entry: %v", afterErr)
			}
			if body, err := os.ReadFile(target); err != nil || string(body) != "keep me" {
				t.Fatalf("refusal changed the symlink target: %q, %v", body, err)
			}
		})
	}
}

func TestDiscoverySocketMustNotSharePrivateIssuerDirectories(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	for _, kind := range []string{"session-socket", "token", "readable-token"} {
		t.Run(kind, func(t *testing.T) {
			socket := discoveryPath(t, "discovery.sock")
			private := filepath.Join(filepath.Dir(socket), "private")
			args := []string{"--discovery-socket", socket}
			if kind == "session-socket" {
				args = append(args, sessionArgs(private, broker.URL)...)
			} else {
				args = append(args, "--"+kind, natsAudience+"="+listenerAccount+"="+private)
			}
			if code, stderr := refused(t, c, args...); code != 1 || !strings.Contains(stderr, filepath.Dir(socket)) {
				t.Fatalf("a shared public/private directory exited %d, want 1 naming the directory:\n%s", code, stderr)
			}
			for _, path := range []string{socket, private} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("refusal wrote %s: %v", path, err)
				}
			}
		})
	}
}

func TestDiscoverySocketStartupFailureClosesPreviouslyOpenedListeners(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	for _, failedSocket := range []string{"discovery", "sessions"} {
		t.Run(failedSocket, func(t *testing.T) {
			discovery := discoveryPath(t, "discovery.sock")
			sessions := testtmp.Socket(t, "sessions.sock")
			occupied := discovery
			if failedSocket == "sessions" {
				occupied = sessions
			}
			if err := os.WriteFile(occupied, []byte("keep me"), 0o600); err != nil {
				t.Fatal(err)
			}
			ln, url := loopback(t)
			defer func() { _ = ln.Close() }()
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			var stderr syncBuffer
			args := append([]string{"--key", writeKey(t), "--url", url, "--listen", "unused", "--discovery-socket", discovery}, sessionArgs(sessions, broker.URL)...)
			code := run(ctx, args, &stderr, c, given(ln), func() { t.Error("startup failure announced readiness") })
			if code != 1 || ctx.Err() != nil || !strings.Contains(stderr.String(), occupied) {
				t.Fatalf("startup failure exited %d (%v), want 1 naming %s:\n%s", code, ctx.Err(), occupied, stderr.String())
			}
			if conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
				_ = conn.Close()
				t.Fatal("startup failure leaked the TCP listener")
			}
			if body, err := os.ReadFile(occupied); err != nil || string(body) != "keep me" {
				t.Fatalf("startup failure replaced the occupied entry: %q, %v", body, err)
			}
			for _, path := range []string{discovery, sessions} {
				if path == occupied {
					continue
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("startup failure left %s: %v", path, err)
				}
			}
		})
	}
}

func TestDiscoverySocketListenerFailureCancelsTokenWritersAndClosesAllListeners(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	discovery := discoveryPath(t, "discovery.sock")
	sessions := testtmp.Socket(t, "sessions.sock")
	file := filepath.Join(t.TempDir(), "token")
	ln, url := loopback(t)
	defer func() { _ = ln.Close() }()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	var stderr syncBuffer
	args := append([]string{"--key", writeKey(t), "--url", url, "--listen", "unused", "--discovery-socket", discovery, "--token", natsAudience + "=" + listenerAccount + "=" + file}, sessionArgs(sessions, broker.URL)...)
	code := run(ctx, args, &stderr, c, given(ln), func() { _ = ln.Close() })
	if code != 1 || ctx.Err() != nil {
		t.Fatalf("listener failure exited %d (%v), want immediate 1:\n%s", code, ctx.Err(), stderr.String())
	}
	for _, path := range []string{discovery, sessions} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("listener failure left %s: %v", path, err)
		}
	}
}
