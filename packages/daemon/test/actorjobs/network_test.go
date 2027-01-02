//go:build actorjobs

package actorjobs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type actorIssuer struct {
	t    *testing.T
	url  string
	key  *ecdsa.PrivateKey
	kid  string
	mint atomic.Int64
}

func startIssuer(t *testing.T, ca *testCA) *actorIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	i := &actorIssuer{t: t, key: key, kid: "actorjobs-key-1"}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	server.TLS = ca.serverConfig("localhost", "127.0.0.1")
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.url, "jwks_uri": i.url + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: i.kid, Algorithm: string(jose.ES256), Use: "sig"}}})
	})
	server.StartTLS()
	t.Cleanup(server.Close)
	i.url = "https://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	return i
}

func (i *actorIssuer) actorToken(atespace, name, uid, audience string, life time.Duration) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: i.key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", i.kid))
	if err != nil {
		return "", err
	}
	now := time.Now()
	i.mint.Add(1)
	return jwt.Signed(signer).Claims(map[string]any{
		"iss": i.url, "aud": []string{audience}, "sub": "actor/" + atespace + "/" + name,
		"exp": now.Add(life).Unix(), "nbf": now.Add(-time.Minute).Unix(), "iat": now.Unix(),
		"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid},
	}).Serialize()
}

type addressBook struct {
	mu     sync.Mutex
	next   int
	actors map[string]int
}

func (b *addressBook) actorIndex(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.actors == nil {
		b.actors = map[string]int{}
	}
	if n, ok := b.actors[key]; ok {
		return n
	}
	b.next++
	b.actors[key] = b.next
	return b.next
}

func actorAddress(index, service int) string {
	return fmt.Sprintf("127.0.%d.%d", 10+index, service)
}

func egressAddress(service int) string {
	return fmt.Sprintf("127.0.1.%d", service)
}

type capture struct {
	mu          sync.Mutex
	connections int
	toServer    []byte
	toClient    []byte
}

func (c *capture) snapshot() (connections int, toServer, toClient []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connections, append([]byte(nil), c.toServer...), append([]byte(nil), c.toClient...)
}

type captureWriter struct {
	c        *capture
	toServer bool
}

func (w captureWriter) Write(p []byte) (int, error) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	if w.toServer {
		w.c.toServer = append(w.c.toServer, p...)
	} else {
		w.c.toClient = append(w.c.toClient, p...)
	}
	return len(p), nil
}

type forwarder struct {
	listen, upstream string
	capture          *capture
	listener         net.Listener
}

func startForwarder(t *testing.T, listen, upstream string) *forwarder {
	t.Helper()
	l, err := net.Listen("tcp", listen)
	if err != nil {
		t.Fatalf("listen on %s to forward to %s: %v", listen, upstream, err)
	}
	f := &forwarder{listen: listen, upstream: upstream, capture: &capture{}, listener: l}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go f.relay(client)
		}
	}()
	return f
}

func (f *forwarder) relay(client net.Conn) {
	backend, err := net.DialTimeout("tcp", f.upstream, 5*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	f.capture.mu.Lock()
	f.capture.connections++
	f.capture.mu.Unlock()
	go func() {
		_, _ = io.Copy(io.MultiWriter(backend, captureWriter{c: f.capture, toServer: true}), client)
		_ = backend.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(io.MultiWriter(client, captureWriter{c: f.capture}), backend)
	_ = client.Close()
	_ = backend.Close()
}

type tlsEndpoint struct {
	addr, host string
	hits       atomic.Int64
	server     *http.Server
}

func startTLSEndpoint(t *testing.T, ca *testCA, addr, host string, handler http.Handler) *tlsEndpoint {
	t.Helper()
	e := &tlsEndpoint{addr: addr, host: host}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen on %s for %s: %v", addr, host, err)
	}
	if handler == nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprintf(w, "actorjobs test endpoint %s answers %s %s\n", host, r.Method, r.URL.Path)
		})
	}
	e.server = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		handler.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = e.server.Serve(tls.NewListener(l, ca.serverConfig(host, hostOnly(addr)))) }()
	t.Cleanup(func() { _ = e.server.Close() })
	return e
}

func hostOnly(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}

func reverseProxy(upstream string) http.Handler {
	client := &http.Client{Timeout: 30 * time.Second}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		out.Header = r.Header.Clone()
		resp, err := client.Do(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}

func dialTLS(ca *testCA, addr, host string, within time.Duration) error {
	config := ca.clientConfig()
	config.ServerName = host
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: within}, "tcp", addr, config)
	if err != nil {
		return err
	}
	return conn.Close()
}
