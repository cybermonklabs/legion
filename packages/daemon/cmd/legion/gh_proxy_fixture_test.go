package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testGhChildEnv = "LEGION_TEST_GH_CHILD_ENV"

type capturedRequest struct {
	host, path, owner, auth string
}

type capturedConnect struct {
	host, auth string
}

type captureProxy struct {
	url, caFile string
	mu          sync.Mutex
	requests    []capturedRequest
	connects    []capturedConnect
	visibility  bool
	answers     map[string]string
	handle      func(http.ResponseWriter, *http.Request, []byte) bool

	relayAnswers  map[string][]ghRelayReply
	relayRequests []ghRelayCapturedRequest
}

var capturedRESTOwner = regexp.MustCompile(`^/repos/([^/]+)/`)
var capturedGitOwner = regexp.MustCompile(`^/([^/]+)/[^/]+/info/refs$`)
var capturedRepository = regexp.MustCompile(`^/repos/[^/]+/[^/]+$`)

var capturedOperation = regexp.MustCompile(`(?:query|mutation)\s+([A-Za-z_]\w*)\s*[({]`)

func (p *captureProxy) answer(key, body string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.answers == nil {
		p.answers = map[string]string{}
	}
	p.answers[key] = body
}

func (p *captureProxy) clearAnswers() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers = nil
}

func startCaptureProxy(t *testing.T) *captureProxy {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "legion capture CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	p := &captureProxy{caFile: filepath.Join(t.TempDir(), "ca.pem")}
	if err := os.WriteFile(p.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	var serial int64 = 1
	var certMu sync.Mutex
	leaf := func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		certMu.Lock()
		serial++
		n := serial
		certMu.Unlock()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
			SerialNumber: big.NewInt(n), Subject: pkix.Name{CommonName: hello.ServerName}, DNSNames: []string{hello.ServerName},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
		}, ca, &key.PublicKey, caKey)
		if err != nil {
			return nil, err
		}
		return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
	}

	inner := &chanListener{conns: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: testwait.Bounded(t, 1<<60, 30*time.Second)}
	go func() { _ = server.Serve(inner) }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = server.Close()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				reader := bufio.NewReader(conn)
				req, err := http.ReadRequest(reader)
				if err != nil || req.Method != http.MethodConnect {
					_ = conn.Close()
					return
				}
				p.mu.Lock()
				p.connects = append(p.connects, capturedConnect{host: req.Host, auth: req.Header.Get("Authorization") + req.Header.Get("Proxy-Authorization")})
				p.mu.Unlock()
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					_ = conn.Close()
					return
				}
				tlsConn := tls.Server(&bufferedConn{Conn: conn, reader: reader}, &tls.Config{GetCertificate: leaf, NextProtos: []string{"http/1.1"}})
				select {
				case inner.conns <- tlsConn:
				case <-inner.done:
					_ = conn.Close()
				}
			}()
		}
	}()
	p.url = "http://" + ln.Addr().String()
	p.visibility = true
	return p
}

func (p *captureProxy) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	request := capturedRequest{host: r.Host, path: r.URL.Path, auth: r.Header.Get("Authorization")}
	switch {
	case capturedRESTOwner.MatchString(r.URL.Path):
		request.owner = strings.ToLower(capturedRESTOwner.FindStringSubmatch(r.URL.Path)[1])
	case capturedGitOwner.MatchString(r.URL.Path):
		request.owner = strings.ToLower(capturedGitOwner.FindStringSubmatch(r.URL.Path)[1])
	case r.URL.Path == "/graphql":
		var query struct {
			Variables map[string]any `json:"variables"`
		}
		if json.Unmarshal(body, &query) == nil {
			if owner, ok := query.Variables["owner"].(string); ok {
				request.owner = strings.ToLower(owner)
			}
		}
	}
	p.mu.Lock()
	p.requests = append(p.requests, request)
	if p.relayAnswers != nil {
		p.relayRequests = append(p.relayRequests, ghRelayCapturedRequest{
			capturedRequest: request, method: r.Method, uri: r.URL.RequestURI(), headers: r.Header.Clone(), body: string(body),
		})
	}
	guardsRead := p.visibility && r.Method == http.MethodGet && r.Host == "api.github.com" && capturedRepository.MatchString(r.URL.Path)
	if guardsRead {
		p.visibility = false
	}
	key := r.Method + " " + r.URL.Path
	if match := capturedOperation.FindStringSubmatch(string(body)); r.URL.Path == "/graphql" && match != nil {
		key = "graphql " + match[1]
	}
	answer, answered := p.answers[key]
	handle := p.handle
	p.mu.Unlock()
	if handle != nil && handle(w, r, body) {
		return
	}
	if p.answerRelay(w, r, body) {
		return
	}
	if guardsRead {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"visibility":"private"}`)
		return
	}
	if answered {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
		return
	}
	if r.URL.Path == "/graphql" && strings.Contains(string(body), "DiscussionCategoryList") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"repository":{"hasDiscussionsEnabled":true,"discussionCategories":{"nodes":[{"id":"C_1","name":"General","slug":"general","emoji":"","isAnswerable":false}]}}}}`)
		return
	}
	switch {
	case r.Host == "github.com" && request.auth == "":
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.WriteHeader(http.StatusUnauthorized)
	case r.Host == "github.com":
		w.WriteHeader(http.StatusForbidden)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func (p *captureProxy) take() []capturedRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	requests := p.requests
	p.requests = nil
	p.visibility = true
	return requests
}

func (p *captureProxy) takeConnects() []capturedConnect {
	p.mu.Lock()
	defer p.mu.Unlock()
	connects := p.connects
	p.connects = nil
	return connects
}

type tunnelProxy struct {
	url      string
	mu       sync.Mutex
	connects []capturedConnect
	relayed  bytes.Buffer
}

func startTunnelProxy(t *testing.T, upstream string) *tunnelProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &tunnelProxy{url: "http://" + ln.Addr().String()}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go p.relay(conn, strings.TrimPrefix(upstream, "http://"))
		}
	}()
	return p
}

func (p *tunnelProxy) relay(conn net.Conn, upstream string) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	req, err := http.ReadRequest(reader)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	p.mu.Lock()
	p.connects = append(p.connects, capturedConnect{host: req.Host, auth: req.Header.Get("Authorization") + req.Header.Get("Proxy-Authorization")})
	p.mu.Unlock()
	next, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer next.Close()
	if err := req.Write(next); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(conn, next)
		close(done)
	}()
	buffer := make([]byte, 32*1024)
	for {
		n, err := reader.Read(buffer)
		if n > 0 {
			p.mu.Lock()
			p.relayed.Write(buffer[:n])
			p.mu.Unlock()
			if _, err := next.Write(buffer[:n]); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	_ = next.(*net.TCPConn).CloseWrite()
	<-done
}

func (p *tunnelProxy) take() ([]capturedConnect, []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	connects, relayed := p.connects, bytes.Clone(p.relayed.Bytes())
	p.connects = nil
	p.relayed.Reset()
	return connects, relayed
}

type chanListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }
