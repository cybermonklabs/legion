package issuer

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	natsAudience    = "envoy-nats"
	listenerAccount = "system:serviceaccount:envoy:listener"
	dispatchAccount = "system:serviceaccount:envoy:dispatch"
)

var (
	keyOnce sync.Once
	keyPEM  []byte
)

func writeKey(t *testing.T) string {
	t.Helper()
	keyOnce.Do(func() {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			panic(err)
		}
		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	})
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type running struct {
	url    string
	stderr *syncBuffer
	stop   func() int
}

func loopback(t *testing.T) (net.Listener, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln, "http://" + ln.Addr().String()
}

func given(ln net.Listener) func(string, string) (net.Listener, error) {
	return func(string, string) (net.Listener, error) { return ln, nil }
}

func start(t *testing.T, c clock.Clock, args ...string) *running {
	t.Helper()
	ln, url := loopback(t)
	ctx, stop := context.WithCancel(context.Background())
	r := &running{url: url, stderr: &syncBuffer{}}
	done, ready := make(chan int, 1), make(chan struct{})
	go func() {
		done <- run(ctx, append([]string{"--key", writeKey(t), "--url", url, "--listen", "unused"}, args...), r.stderr, c, given(ln), func() { close(ready) })
	}()
	select {
	case <-ready:
	case code := <-done:
		stop()
		t.Fatalf("the issuer exited %d before it was ready:\n%s", code, r.stderr)
	case <-time.After(20 * time.Second):
		stop()
		t.Fatalf("the issuer was not ready within 20 s:\n%s", r.stderr)
	}
	r.stop = sync.OnceValue(func() int {
		stop()
		return <-done
	})
	t.Cleanup(func() { r.stop() })
	return r
}

func refused(t *testing.T, c clock.Clock, args ...string) (int, string) {
	t.Helper()
	ln, url := loopback(t)
	defer func() { _ = ln.Close() }()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	var stderr syncBuffer
	code := run(ctx, append([]string{"--key", writeKey(t), "--url", url, "--listen", "unused"}, args...), &stderr, c, given(ln), func() {})
	if ctx.Err() != nil {
		t.Fatalf("the issuer served until its context ended, where it should have refused:\n%s", stderr.String())
	}
	return code, stderr.String()
}

func provider(t *testing.T, url string, c clock.Clock) *kubernetes.Provider {
	t.Helper()
	p, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{Name: "machine", URL: url}}, Clock: c, WaitArm: testwait.BoundArm(t)})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return p
}

func awaitToken(t *testing.T, path string) string {
	t.Helper()
	return testwait.UntilPolling(t, 5*time.Millisecond, "the token in "+path, func() (string, bool) {
		raw, err := os.ReadFile(path)
		return strings.TrimSpace(string(raw)), err == nil
	})
}

func payload(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the token is not a compact JWS: %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("parse the payload: %v", err)
	}
	return claims
}

func TestAServiceTokenIsTakenByTheBrokersKubernetesVerifierAsItsAccount(t *testing.T) {
	c := clocktest.New(time.Now())
	file := filepath.Join(t.TempDir(), "token")
	r := start(t, c, "--token", natsAudience+"="+listenerAccount+"="+file)
	token := awaitToken(t, file)

	caller, err := provider(t, r.url, c).CallerVerifier([]string{natsAudience}).VerifyCaller(context.Background(), token)
	if err != nil {
		t.Fatalf("the broker's verifier refused the listener's token: %v", err)
	}
	if caller.Account.Kind != kubernetes.Kind || caller.Account.Address != listenerAccount || caller.Issuer != "machine" {
		t.Fatalf("the token verified as %+v, want the Kubernetes account %s of the issuer machine", caller, listenerAccount)
	}
	if life := caller.Expiry.Sub(caller.IssuedAt); caller.IssuedAt.IsZero() || life != time.Hour {
		t.Fatalf("the token was issued at %v and expires at %v, want iat set and a life of one hour", caller.IssuedAt, caller.Expiry)
	}
	if _, err := provider(t, r.url, c).CallerVerifier([]string{"another-audience"}).VerifyCaller(context.Background(), token); !errors.Is(err, oidc.ErrAudience) {
		t.Fatalf("a verifier of another audience answered %v, want ErrAudience", err)
	}
}

func TestTheLifetimeIsFromAMinuteToAnHourAndRenewsAtASixthOfIt(t *testing.T) {
	c := clocktest.New(time.Now())
	file := filepath.Join(t.TempDir(), "token")
	start(t, c, "--lifetime", "12m", "--token", natsAudience+"="+listenerAccount+"="+file)
	first := awaitToken(t, file)
	claims := payload(t, first)
	if exp, iat := claims["exp"].(float64), claims["iat"].(float64); exp-iat != 12*60 {
		t.Fatalf("a token of --lifetime 12m lives %v s, want 720", exp-iat)
	}
	due := c.AwaitArmed(t, "the renewal", 1)[0]
	if got := due.Sub(c.Now()); got != 2*time.Minute {
		t.Fatalf("a token of 12 minutes is renewed after %v, want 2m", got)
	}
	c.Set(due)
	testwait.UntilPolling(t, 5*time.Millisecond, "the renewed token", func() (string, bool) {
		token := awaitToken(t, file)
		return token, token != first
	})

	for _, lifetime := range []string{"59s", "61m"} {
		if code, stderr := refused(t, c, "--lifetime", lifetime); code != exitUsage || !strings.Contains(stderr, "--lifetime") {
			t.Errorf("--lifetime %s exited %d (%s), want 2 naming --lifetime", lifetime, code, stderr)
		}
	}
}

func TestEachTokenFileHasItsModeAndNoDirectoryIsMade(t *testing.T) {
	c := clocktest.New(time.Now())
	private, shared := t.TempDir(), t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	start(t, c,
		"--token", natsAudience+"="+listenerAccount+"="+filepath.Join(private, "token"),
		"--readable-token", natsAudience+"="+dispatchAccount+"="+filepath.Join(shared, "token"))
	for _, want := range []struct {
		dir  string
		mode os.FileMode
	}{{private, 0o600}, {shared, 0o644}} {
		awaitToken(t, filepath.Join(want.dir, "token"))
		info, err := os.Stat(filepath.Join(want.dir, "token"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want.mode {
			t.Errorf("%s has mode %04o, want %04o", filepath.Join(want.dir, "token"), info.Mode().Perm(), want.mode)
		}
	}
	if info, err := os.Stat(shared); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the readable token's directory is %v (%v), want its mode 0755 left as the install made it", info.Mode().Perm(), err)
	}

	missing := filepath.Join(t.TempDir(), "absent")
	code, stderr := refused(t, c, "--token", natsAudience+"="+listenerAccount+"="+filepath.Join(missing, "token"))
	if code != 1 || !strings.Contains(stderr, missing) {
		t.Fatalf("a token directory that does not exist exited %d, want 1 naming it:\n%s", code, stderr)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the issuer made the missing directory %s (%v); it never makes one", missing, err)
	}
}
