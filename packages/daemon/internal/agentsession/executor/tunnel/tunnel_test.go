//go:build linux

package tunnel

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/http2"
)

const (
	testClaim      = "claim-a"
	testGeneration = 3
	testServerName = "harness.test"
	testBroker     = "https://broker.test"
)

// testTLS makes a CA and a server certificate for testServerName, and the two sides' settings.
func testTLS(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: testServerName}, DNSNames: []string{testServerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	server = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13,
	}
	return server, &tls.Config{RootCAs: pool, ServerName: testServerName}
}

type verifierEvent struct {
	kind, detail string
}

type fakeVerifier struct {
	podUID    string
	proofURL  func(claim, nonce string) string
	enrolErr  error
	verifyErr error
	admitErr  error

	mu     sync.Mutex
	events []verifierEvent
}

func (f *fakeVerifier) record(kind, detail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, verifierEvent{kind, detail})
}

func (f *fakeVerifier) seen(kind string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events {
		if e.kind == kind {
			out = append(out, e.detail)
		}
	}
	return out
}

func (f *fakeVerifier) Enrol(_ context.Context, claim string, generation uint64, thumbprint, podToken string) (string, error) {
	f.record("enrol", fmt.Sprintf("%s/%d %s %s", claim, generation, thumbprint, podToken))
	return "enrolment-1", f.enrolErr
}

func (f *fakeVerifier) ProofURL(claim, nonce string) (string, error) {
	f.record("challenge", nonce)
	if f.proofURL != nil {
		return f.proofURL(claim, nonce), nil
	}
	return testBroker + "/v1/harness-enrollments/" + claim + "/" + nonce, nil
}

func (f *fakeVerifier) Verify(_ context.Context, claim string, generation uint64, nonce, proof string) (string, error) {
	f.record("verify", fmt.Sprintf("%s/%d %s %s", claim, generation, nonce, proof))
	if f.verifyErr != nil {
		return "", f.verifyErr
	}
	return f.podUID, nil
}

func (f *fakeVerifier) Admit(_ context.Context, p Peer) error {
	f.record("admit", fmt.Sprintf("%s %s %s %s", p.Link, p.ExecutorID, p.Incarnation, p.PodUID))
	return f.admitErr
}

// recordingProver signs whatever Open hands it, so a test sees what Open let through. Its nonce is
// derived here from the connection, with the exporter's label and size written out rather than
// taken from the package, so a package that derived another value would fail the proof check.
type recordingProver struct {
	mu     sync.Mutex
	urls   []string
	nonces []string
}

func (p *recordingProver) Prove(state tls.ConnectionState, claim, proofURL string) (string, error) {
	ekm, err := state.ExportKeyingMaterial("EXPORTER-legion-harness-enrollment", []byte(claim), 32)
	if err != nil {
		return "", err
	}
	nonce := base64.RawURLEncoding.EncodeToString(ekm)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.urls = append(p.urls, proofURL)
	p.nonces = append(p.nonces, nonce)
	return "proof-for-" + nonce, nil
}

func (p *recordingProver) signed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.urls...)
}

type fakeEnrolment struct {
	pending  bool
	enrolled []string
}

func (e *fakeEnrolment) Pending() (Enrol, bool, error) {
	return Enrol{Thumbprint: "thumb-1", PodToken: "pod-token-1"}, e.pending, nil
}

func (e *fakeEnrolment) Enrolled(id string) error {
	e.enrolled = append(e.enrolled, id)
	e.pending = false
	return nil
}

type accepted struct {
	peer Peer
	err  error
}

// harness listens on loopback and runs Accept on each connection.
func harness(t *testing.T, cfg *tls.Config, v Verifier) (string, <-chan accepted) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	out := make(chan accepted, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				peer, err := Accept(context.Background(), tls.Server(conn, cfg), v)
				out <- accepted{peer, err}
			}()
		}
	}()
	return ln.Addr().String(), out
}

func client(addr string, cfg *tls.Config, p Prover, e Enrolment) *Client {
	return &Client{Address: addr, TLS: cfg, Claim: testClaim, Generation: testGeneration, Broker: testBroker, Prover: p, Enrolment: e}
}

func receive(t *testing.T, results <-chan accepted) accepted {
	t.Helper()
	select {
	case r := <-results:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("Accept did not return")
		return accepted{}
	}
}

func TestServeLinkReversesHTTP2Roles(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	v := &fakeVerifier{podUID: "pod-1"}
	addr, results := harness(t, serverTLS, v)
	incarnation := uuid.New()
	conn, err := client(addr, clientTLS, &recordingProver{}, nil).Open(context.Background(), LinkServe, incarnation)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r := receive(t, results)
	if r.err != nil {
		t.Fatalf("Accept: %v", r.err)
	}
	p := r.peer
	if p.Link != LinkServe || p.Claim != testClaim || p.Generation != testGeneration || p.ExecutorID != "claim-a/3" ||
		p.Incarnation != incarnation || p.PodUID != "pod-1" {
		t.Fatalf("peer = %+v", p)
	}
	// The executor serves on the connection it dialled; the harness is the HTTP/2 client.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "pong "+r.Header.Get("Authorization"))
	})
	go (&http2.Server{}).ServeConn(conn, &http2.ServeConnOpts{Handler: mux})
	cc, err := (&http2.Transport{}).NewClientConn(p.Conn)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://executor/ping", nil)
	req.Header.Set("Authorization", "Bearer token-1")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("the harness's request over the serve link: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "pong Bearer token-1" {
		t.Fatalf("answer = %q", body)
	}
	if got := v.seen("enrol"); len(got) != 0 {
		t.Fatalf("a serve link enrolled: %v", got)
	}
}

func TestLogLinkEnrolsBeforeTheChallenge(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	v := &fakeVerifier{podUID: "pod-1"}
	addr, results := harness(t, serverTLS, v)
	enrol := &fakeEnrolment{pending: true}
	conn, err := client(addr, clientTLS, &recordingProver{}, enrol).Open(context.Background(), LinkLog, uuid.Nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = conn.Close()
	r := receive(t, results)
	if r.err != nil {
		t.Fatalf("Accept: %v", r.err)
	}
	if r.peer.Link != LinkLog || r.peer.Incarnation != uuid.Nil {
		t.Fatalf("peer = %+v", r.peer)
	}
	if len(enrol.enrolled) != 1 || enrol.enrolled[0] != "enrolment-1" {
		t.Fatalf("the executor kept %v", enrol.enrolled)
	}
	v.mu.Lock()
	order := fmt.Sprint(v.events)
	v.mu.Unlock()
	if len(v.events) != 4 || v.events[0].kind != "enrol" || v.events[1].kind != "challenge" || v.events[2].kind != "verify" || v.events[3].kind != "admit" {
		t.Fatalf("the harness's steps = %s, want enrol, challenge, verify, admit", order)
	}
	if v.events[0].detail != "claim-a/3 thumb-1 pod-token-1" {
		t.Fatalf("relayed %q", v.events[0].detail)
	}
	// Enrolled now: the next log link sends no enrolment.
	conn, err = client(addr, clientTLS, &recordingProver{}, enrol).Open(context.Background(), LinkLog, uuid.Nil)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	_ = conn.Close()
	receive(t, results)
	if got := v.seen("enrol"); len(got) != 1 {
		t.Fatalf("enrolments = %v, want one", got)
	}
}

func TestBothSidesDeriveTheSameNonceAndItBindsTheConnection(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	v := &fakeVerifier{podUID: "pod-1"}
	addr, results := harness(t, serverTLS, v)
	prover := &recordingProver{}
	c := client(addr, clientTLS, prover, nil)
	for range 2 {
		conn, err := c.Open(context.Background(), LinkServe, uuid.New())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		_ = conn.Close()
		if r := receive(t, results); r.err != nil {
			t.Fatalf("Accept: %v", r.err)
		}
	}
	nonces, verified := v.seen("challenge"), v.seen("verify")
	if len(nonces) != 2 || nonces[0] == nonces[1] || len(nonces[0]) != 43 {
		t.Fatalf("nonces = %q: want two different 43-character nonces", nonces)
	}
	prover.mu.Lock()
	own := append([]string(nil), prover.nonces...)
	prover.mu.Unlock()
	for i, n := range nonces {
		if own[i] != n {
			t.Fatalf("the harness's nonce %d is %q, and the exporter of the executor's side of the connection is %q", i, n, own[i])
		}
		if want := fmt.Sprintf("claim-a/3 %s proof-for-%s", n, n); verified[i] != want {
			t.Fatalf("verified %q, want %q", verified[i], want)
		}
	}
}

func TestExecutorSignsNothingForAnotherURL(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	enrolments := testBroker + "/v1/harness-enrollments/"
	zeros := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	for _, tc := range []struct {
		name string
		url  func(claim, nonce string) string
	}{
		{"another broker", func(c, n string) string { return "https://other.test/v1/harness-enrollments/" + c + "/" + n }},
		{"another route", func(_, n string) string { return testBroker + "/v1/secrets/read?x=" + n }},
		{"another claim", func(_, n string) string { return enrolments + "claim-b/" + n }},
		{"another nonce", func(c, _ string) string { return enrolments + c + "/" + zeros }},
		{"a short nonce", func(c, n string) string { return enrolments + c + "/" + n[:20] }},
		{"a query", func(c, n string) string { return enrolments + c + "/" + n + "?x=1" }},
		{"plain HTTP", func(c, n string) string { return "http://broker.test/v1/harness-enrollments/" + c + "/" + n }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &fakeVerifier{podUID: "pod-1", proofURL: tc.url}
			addr, results := harness(t, serverTLS, v)
			prover := &recordingProver{}
			_, err := client(addr, clientTLS, prover, nil).Open(context.Background(), LinkServe, uuid.New())
			if err == nil || !strings.Contains(err.Error(), "refuse to sign") {
				t.Fatalf("Open = %v, want a refusal to sign", err)
			}
			if r := receive(t, results); r.err == nil {
				t.Fatal("Accept accepted a link that sent no proof")
			}
			if got := prover.signed(); len(got) != 0 {
				t.Fatalf("the executor's key signed %v", got)
			}
			if got := v.seen("verify"); len(got) != 0 {
				t.Fatalf("the harness verified %v", got)
			}
		})
	}
}

func TestOpenRefusesBeforeDialling(t *testing.T) {
	_, clientTLS := testTLS(t)
	skips := clientTLS.Clone()
	skips.InsecureSkipVerify = true
	for _, tc := range []struct {
		name   string
		tls    *tls.Config
		broker string
	}{
		{"a TLS config that skips the certificate check", skips, testBroker},
		{"a broker over plain HTTP", clientTLS, "http://broker.test"},
		{"a broker URL with a query", clientTLS, testBroker + "?x=1"},
		{"no broker", clientTLS, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialled := false
			c := client("127.0.0.1:1", tc.tls, &recordingProver{}, &fakeEnrolment{pending: true})
			c.Broker = tc.broker
			c.Dial = func(context.Context, string, string) (net.Conn, error) {
				dialled = true
				return nil, errors.New("dialled")
			}
			if _, err := c.Open(context.Background(), LinkLog, uuid.Nil); err == nil {
				t.Fatal("Open went ahead")
			}
			if dialled {
				t.Fatal("Open dialled the harness, where the pod token would follow")
			}
		})
	}
}

func TestAStaleServeLinkIsRefusedBeforeItIsAccepted(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	v := &fakeVerifier{podUID: "pod-1", admitErr: &Refusal{Code: CodeIncarnation, Reason: "replaced"}}
	addr, results := harness(t, serverTLS, v)
	incarnation := uuid.New()
	_, err := client(addr, clientTLS, &recordingProver{}, nil).Open(context.Background(), LinkServe, incarnation)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != CodeIncarnation {
		t.Fatalf("Open = %v, want an incarnation refusal in the handshake", err)
	}
	if r := receive(t, results); !errors.As(r.err, &refusal) || refusal.Code != CodeIncarnation {
		t.Fatalf("Accept = %v, want an incarnation refusal", r.err)
	}
	if got := v.seen("admit"); len(got) != 1 || got[0] != fmt.Sprintf("serve claim-a/3 %s pod-1", incarnation) {
		t.Fatalf("admitted %v", got)
	}
}

func TestRefusalsReachTheExecutorWithTheirCode(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"pod", &Refusal{Code: CodePod, Reason: "another pod"}, CodePod},
		{"wrapped", fmt.Errorf("check: %w", &Refusal{Code: CodeStale, Reason: "newer generation"}), CodeStale},
		{"plain error", errors.New("the broker did not answer"), CodeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &fakeVerifier{podUID: "pod-1", verifyErr: tc.err}
			addr, results := harness(t, serverTLS, v)
			_, err := client(addr, clientTLS, &recordingProver{}, nil).Open(context.Background(), LinkServe, uuid.New())
			var refusal *Refusal
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("Open = %v, want a %s refusal", err, tc.code)
			}
			r := receive(t, results)
			if !errors.As(r.err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("Accept = %v, want a %s refusal", r.err, tc.code)
			}
		})
	}
}

func TestOnlyTLS13(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	t.Run("the harness refuses TLS 1.2", func(t *testing.T) {
		old := serverTLS.Clone()
		old.MinVersion = tls.VersionTLS12
		v := &fakeVerifier{podUID: "pod-1"}
		addr, results := harness(t, old, v)
		raw, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		cfg := clientTLS.Clone()
		cfg.MaxVersion = tls.VersionTLS12
		conn := tls.Client(raw, cfg)
		defer conn.Close()
		if err := conn.Handshake(); err != nil {
			t.Fatalf("TLS 1.2 handshake: %v", err)
		}
		r := receive(t, results)
		var refusal *Refusal
		if !errors.As(r.err, &refusal) || refusal.Code != CodeMalformed {
			t.Fatalf("Accept = %v, want a malformed refusal", r.err)
		}
		if got := v.seen("challenge"); len(got) != 0 {
			t.Fatalf("the harness challenged a TLS 1.2 link: %v", got)
		}
	})
	t.Run("the executor offers TLS 1.3 alone", func(t *testing.T) {
		offered := make(chan []uint16, 1)
		old := serverTLS.Clone()
		old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		old.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			offered <- hello.SupportedVersions
			return nil, nil
		}
		addr, _ := harness(t, old, &fakeVerifier{podUID: "pod-1"})
		cfg := clientTLS.Clone()
		cfg.MinVersion = tls.VersionTLS12
		if _, err := client(addr, cfg, &recordingProver{}, nil).Open(context.Background(), LinkServe, uuid.New()); err == nil {
			t.Fatal("Open completed with a TLS 1.2 harness")
		}
		select {
		case versions := <-offered:
			if len(versions) != 1 || versions[0] != tls.VersionTLS13 {
				t.Fatalf("the executor offered %x, want TLS 1.3 alone", versions)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the harness saw no ClientHello")
		}
	})
	t.Run("the executor refuses another server name", func(t *testing.T) {
		addr, _ := harness(t, serverTLS, &fakeVerifier{podUID: "pod-1"})
		cfg := clientTLS.Clone()
		cfg.ServerName = "other.test"
		if _, err := client(addr, cfg, &recordingProver{}, nil).Open(context.Background(), LinkServe, uuid.New()); err == nil {
			t.Fatal("Open trusted a certificate for another name")
		}
	})
}

func TestHelloRules(t *testing.T) {
	inc := uuid.New().String()
	enrol := &Enrol{Thumbprint: "t", PodToken: "p"}
	base := Hello{Type: TypeHello, V: Version, Link: LinkLog, Claim: testClaim, Generation: 1}
	for _, tc := range []struct {
		name string
		edit func(*Hello)
		ok   bool
	}{
		{"log link that registers", func(*Hello) {}, true},
		{"log link that resumes", func(h *Hello) { h.Incarnation = inc }, true},
		{"log link that enrols", func(h *Hello) { h.Enrol = enrol }, true},
		{"serve link", func(h *Hello) { h.Link, h.Incarnation = LinkServe, inc }, true},
		{"serve link without its incarnation", func(h *Hello) { h.Link = LinkServe }, false},
		{"serve link that enrols", func(h *Hello) { h.Link, h.Incarnation, h.Enrol = LinkServe, inc, enrol }, false},
		{"resume that enrols", func(h *Hello) { h.Incarnation, h.Enrol = inc, enrol }, false},
		{"enrolment without the pod token", func(h *Hello) { h.Enrol = &Enrol{Thumbprint: "t"} }, false},
		{"another version", func(h *Hello) { h.V = 2 }, false},
		{"another type", func(h *Hello) { h.Type = TypeProof }, false},
		{"unknown link", func(h *Hello) { h.Link = "shell" }, false},
		{"claim with a slash", func(h *Hello) { h.Claim = "claim/a" }, false},
		{"no generation", func(h *Hello) { h.Generation = 0 }, false},
		{"nil incarnation", func(h *Hello) { h.Incarnation = uuid.Nil.String() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := base
			tc.edit(&h)
			if _, err := h.check(); (err == nil) != tc.ok {
				t.Fatalf("check() = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestReadLineLeavesTheRestUnread(t *testing.T) {
	r := bytes.NewReader([]byte("{\"type\":\"x\"}\nPRI * HTTP/2.0"))
	line, err := readLine(r)
	if err != nil || string(line) != `{"type":"x"}` {
		t.Fatalf("readLine = %q, %v", line, err)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "PRI * HTTP/2.0" {
		t.Fatalf("left %q unread, want the HTTP/2 preface", rest)
	}
	if line, err := readLine(strings.NewReader(strings.Repeat("a", MaxLine-1) + "\n")); err != nil || len(line) != MaxLine-1 {
		t.Fatalf("a line of MaxLine bytes with its newline: %d bytes, %v", len(line), err)
	}
	_, err = readLine(strings.NewReader(strings.Repeat("a", MaxLine) + "\n"))
	if err == nil || errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("readLine of a line one byte over MaxLine = %v, want the length refusal", err)
	}
}

func TestNonceNeedsTLS13AndAClaim(t *testing.T) {
	if _, err := Nonce(tls.ConnectionState{HandshakeComplete: true, Version: tls.VersionTLS12}, testClaim); err == nil {
		t.Fatal("Nonce of a TLS 1.2 connection")
	}
	if _, err := Nonce(tls.ConnectionState{Version: tls.VersionTLS13}, testClaim); err == nil {
		t.Fatal("Nonce of an unfinished handshake")
	}
}
