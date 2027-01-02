package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

const (
	harnessTestBroker     = "https://broker.example"
	harnessTestClaim      = "legion-demo-implementer"
	harnessTestEnrollment = "enrollment-1"
	harnessDaemonName     = "daemon.test"
	harnessHarnessName    = "harness.test"
)

// harnessLiteralLabel is the exporter label written out, so that a change of the package's label
// fails these tests rather than being followed by them.
const harnessLiteralLabel = "EXPORTER-legion-harness-enrollment"

const harnessRefusedConn = "needs a connection that DialHarnessEnrollmentConn opened and verified"

type harnessSignInput struct {
	key          *ecdsa.PrivateKey
	enrollmentID string
	broker       string
	conn         *HarnessEnrollmentClientConn
	claim        string
	target       string
}

func (in harnessSignInput) sign(now time.Time) (string, error) {
	return SignHarnessEnrollmentProof(in.key, in.enrollmentID, in.broker, in.conn, in.claim, in.target, now)
}

func harnessTarget(broker, claim, nonce string) string {
	return broker + "/v1/harness-enrollments/" + claim + "/" + nonce
}

func harnessKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// harnessPKI is a test CA and two leaves that it issued, one for the daemon's name and one for the
// harness's name. Each leaf can serve, and can also authenticate a client.
type harnessPKI struct {
	roots   *x509.CertPool
	daemon  tls.Certificate
	harness tls.Certificate
}

func newHarnessPKI(t *testing.T) harnessPKI {
	t.Helper()
	now := time.Now()
	return newHarnessPKIValid(t, now.Add(-time.Hour), now.Add(time.Hour))
}

// newHarnessPKIValid is a harnessPKI whose CA and leaves are valid from notBefore to notAfter.
func newHarnessPKIValid(t *testing.T, notBefore, notAfter time.Time) harnessPKI {
	t.Helper()
	caKey := harnessKey(t)
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "harness enrollment test CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	leaf := func(serial int64, name string) tls.Certificate {
		key := harnessKey(t)
		template := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: name},
			DNSNames:     []string{name},
			NotBefore:    notBefore,
			NotAfter:     notAfter,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}
	}
	return harnessPKI{roots: roots, daemon: leaf(2, harnessDaemonName), harness: leaf(3, harnessHarnessName)}
}

func harnessServerConfig(certificate tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{certificate}}
}

// harnessLoopback returns both ends of one TCP connection on the loopback interface. The kernel
// buffers each direction, so an end that stops reading after a refused handshake cannot block the
// other end's writes, as it can over net.Pipe.
func harnessLoopback(t *testing.T) (server, client net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	type accepted struct {
		conn net.Conn
		err  error
	}
	accepts := make(chan accepted, 1)
	go func() {
		conn, err := listener.Accept()
		accepts <- accepted{conn: conn, err: err}
	}()
	client, err = net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	got := <-accepts
	if got.err != nil {
		t.Fatal(got.err)
	}
	t.Cleanup(func() { _ = got.conn.Close() })
	return got.conn, client
}

// harnessServe runs the server end of a TLS handshake on raw in the background. The channel gets
// the handshake's result.
func harnessServe(t *testing.T, raw net.Conn, cfg *tls.Config) (*tls.Conn, <-chan error) {
	t.Helper()
	server := tls.Server(raw, cfg)
	t.Cleanup(func() { _ = server.Close() })
	ctx := t.Context()
	served := make(chan error, 1)
	go func() { served <- server.HandshakeContext(ctx) }()
	return server, served
}

// harnessHandshakeBound bounds the wait for the server end's handshake, so that a dial that
// leaves its connection open fails its own test rather than the test binary's deadline.
const harnessHandshakeBound = 10 * time.Second

// harnessServed is the result of the server handshake that served reports. A dial that ended,
// with a connection or a refusal, has finished or closed its end, so the result comes at once.
func harnessServed(t *testing.T, served <-chan error) error {
	t.Helper()
	select {
	case err := <-served:
		return err
	case <-time.After(harnessHandshakeBound):
		t.Fatalf("the server's handshake did not end within %s of the dial: the dial left its connection open", harnessHandshakeBound)
		return nil
	}
}

// harnessPair runs a TLS handshake between tls.Server and tls.Client over loopback, without
// DialHarnessEnrollmentConn, and returns both ends.
func harnessPair(t *testing.T, serverCfg, clientCfg *tls.Config) (server, client *tls.Conn) {
	t.Helper()
	serverRaw, clientRaw := harnessLoopback(t)
	server, served := harnessServe(t, serverRaw, serverCfg)
	client = tls.Client(clientRaw, clientCfg)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.HandshakeContext(t.Context()); err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	if err := harnessServed(t, served); err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	return server, client
}

// harnessDial dials a harness enrollment connection, verified against the test CA for the daemon's
// name, to a server that serves the daemon's leaf. It returns the server end and the client end.
func harnessDial(t *testing.T, pki harnessPKI) (*tls.Conn, *HarnessEnrollmentClientConn) {
	t.Helper()
	serverRaw, clientRaw := harnessLoopback(t)
	server, served := harnessServe(t, serverRaw, harnessServerConfig(pki.daemon))
	client, err := DialHarnessEnrollmentConn(t.Context(), clientRaw, &tls.Config{RootCAs: pki.roots}, harnessDaemonName)
	if err != nil {
		t.Fatalf("dial %s: %v", harnessDaemonName, err)
	}
	t.Cleanup(func() { _ = client.Conn().Close() })
	if err := harnessServed(t, served); err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	return server, client
}

// harnessDialRefused dials serverName on a server that serves certificate with at most serverMax
// (0 for the default), expects a refusal, and returns the refusal and the server handshake's result.
func harnessDialRefused(t *testing.T, certificate tls.Certificate, serverMax uint16, cfg *tls.Config, serverName string) (refusal, served error) {
	t.Helper()
	serverRaw, clientRaw := harnessLoopback(t)
	serverCfg := harnessServerConfig(certificate)
	serverCfg.MaxVersion = serverMax
	_, result := harnessServe(t, serverRaw, serverCfg)
	conn, err := DialHarnessEnrollmentConn(t.Context(), clientRaw, cfg, serverName)
	if conn != nil || err == nil {
		t.Fatalf("the dial of %q gave a connection, %v; want a refusal", serverName, err)
	}
	return err, harnessServed(t, result)
}

func harnessNonce(t *testing.T, conn *tls.Conn, claim string) string {
	t.Helper()
	nonce, err := HarnessEnrollmentNonce(conn, claim)
	if err != nil {
		t.Fatalf("nonce for %q: %v", claim, err)
	}
	return nonce
}

// harnessExport is conn's keying material for the literal label and claim, as the test computes
// it without the package.
func harnessExport(t *testing.T, conn *tls.Conn, claim string) []byte {
	t.Helper()
	state := conn.ConnectionState()
	exported, err := state.ExportKeyingMaterial(harnessLiteralLabel, []byte(claim), 32)
	if err != nil {
		t.Fatalf("export keying material for %q: %v", claim, err)
	}
	return exported
}

// harnessSwapCase swaps the case of each ASCII letter, which gives another base64url nonce.
func harnessSwapCase(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case 'a' <= r && r <= 'z':
			return r - 'a' + 'A'
		case 'A' <= r && r <= 'Z':
			return r - 'A' + 'a'
		}
		return r
	}, s)
}

func TestSignHarnessEnrollmentProofSignsOverTheConnectionItDialled(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pki := newHarnessPKI(t)
	serverRaw, clientRaw := harnessLoopback(t)
	serverCfg := harnessServerConfig(pki.daemon)
	serverCfg.NextProtos = []string{"legion-harness"}
	server, served := harnessServe(t, serverRaw, serverCfg)
	cfg := &tls.Config{RootCAs: pki.roots, NextProtos: []string{"legion-harness"}, MinVersion: tls.VersionTLS12}
	conn, err := DialHarnessEnrollmentConn(t.Context(), clientRaw, cfg, harnessDaemonName)
	if err != nil {
		t.Fatalf("dial %s with the test CA: %v", harnessDaemonName, err)
	}
	t.Cleanup(func() { _ = conn.Conn().Close() })
	if err := harnessServed(t, served); err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	if cfg.ServerName != "" || cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("the dial changed its caller's config rather than a clone: ServerName %q, MinVersion %#x", cfg.ServerName, cfg.MinVersion)
	}
	if got := conn.Conn().ConnectionState().NegotiatedProtocol; got != "legion-harness" {
		t.Fatalf("negotiated protocol = %q; the dial did not keep the config's NextProtos", got)
	}
	nonce := harnessNonce(t, conn.Conn(), harnessTestClaim)
	if atServer := harnessNonce(t, server, harnessTestClaim); atServer != nonce || len(nonce) != 43 {
		t.Fatalf("the server end's nonce %q and the client end's nonce %q differ, or are not 43 characters", atServer, nonce)
	}
	lookup := func(_ context.Context, id string) (proof.Enrollment, bool, error) {
		return proof.Enrollment{Thumbprint: thumbprint}, id == harnessTestEnrollment, nil
	}
	replay := func(context.Context, string, time.Time) (bool, error) { return true, nil }
	verifier := proof.Verifier{Skew: time.Minute, Lookup: lookup, Replay: replay}
	now := time.Now()
	route := "/v1/harness-enrollments/legion-demo-implementer/" + nonce
	cases := []struct {
		name   string
		broker string
		target string
	}{
		{name: "the configured broker", broker: harnessTestBroker, target: "https://broker.example" + route},
		{name: "a broker with trailing slashes", broker: harnessTestBroker + "//", target: "https://broker.example" + route},
		{name: "a broker host in mixed case", broker: "https://Broker.Example", target: "https://Broker.Example" + route},
		{name: "a broker with an explicit port", broker: "https://broker.example:8443", target: "https://broker.example:8443" + route},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := harnessSignInput{key: key, enrollmentID: harnessTestEnrollment, broker: c.broker, conn: conn, claim: harnessTestClaim, target: c.target}
			signed, err := in.sign(now)
			if err != nil || signed == "" {
				t.Fatalf("signed = %q, %v", signed, err)
			}
			subject, err := verifier.Verify(t.Context(), signed, http.MethodPost, c.target, now)
			if err != nil || subject.EnrollmentID != harnessTestEnrollment || subject.Thumbprint != thumbprint {
				t.Fatalf("the proof does not verify for POST %s: %+v, %v", c.target, subject, err)
			}
			if _, err := verifier.Verify(t.Context(), signed, http.MethodPost, c.target+"x", now); err == nil {
				t.Fatal("the proof verified for another target")
			}
			if _, err := verifier.Verify(t.Context(), signed, http.MethodGet, c.target, now); err == nil {
				t.Fatal("the proof verified for another method")
			}
		})
	}
}

func TestSignHarnessEnrollmentProofRefusesTheServerEndOfAMutualTLSConnection(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pki := newHarnessPKI(t)
	serverCfg := harnessServerConfig(pki.harness)
	serverCfg.ClientAuth = tls.RequireAndVerifyClientCert
	serverCfg.ClientCAs = pki.roots
	clientCfg := &tls.Config{RootCAs: pki.roots, ServerName: harnessHarnessName, Certificates: []tls.Certificate{pki.daemon}, MinVersion: tls.VersionTLS13}
	serverEnd, clientEnd := harnessPair(t, serverCfg, clientCfg)

	// The server required a client certificate and verified it, and the client presented the one for
	// the configured name. So the server end passes each check that a *tls.Conn allows, and a signer
	// that took a *tls.Conn would sign over it.
	state := serverEnd.ConnectionState()
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 || len(state.VerifiedChains) == 0 {
		t.Fatalf("the server end holds no verified TLS 1.3 chain (complete %v, version %#x, %d chains), so it shows nothing",
			state.HandshakeComplete, state.Version, len(state.VerifiedChains))
	}
	if err := state.VerifiedChains[0][0].VerifyHostname(harnessDaemonName); err != nil {
		t.Fatalf("the client certificate that the server end verified is not valid for %q, so it shows nothing: %v", harnessDaemonName, err)
	}
	target := harnessTarget(harnessTestBroker, harnessTestClaim, harnessNonce(t, serverEnd, harnessTestClaim))

	// Code outside this package can set no field of a HarnessEnrollmentClientConn, not even through
	// reflect, so there a value is the zero value or one that DialHarnessEnrollmentConn returned.
	fields := reflect.TypeFor[HarnessEnrollmentClientConn]()
	zero := reflect.ValueOf(&HarnessEnrollmentClientConn{}).Elem()
	if fields.NumField() == 0 {
		t.Fatal("HarnessEnrollmentClientConn has no fields, so the check below enumerates nothing")
	}
	for i := range fields.NumField() {
		if field := fields.Field(i); field.IsExported() || zero.Field(i).CanSet() {
			t.Fatalf("the field %s of HarnessEnrollmentClientConn can be set outside the package", field.Name)
		}
	}

	// DialHarnessEnrollmentConn, the one maker of a HarnessEnrollmentClientConn, runs a client
	// handshake of its own on whatever it is given. Given the server end, it starts a new handshake
	// inside that connection, whose first bytes are a TLS handshake record, and the peer, which serves
	// no TLS inside it, leaves the dial with nothing.
	first := make(chan []byte, 1)
	go func() {
		header := make([]byte, 5)
		_, _ = io.ReadFull(clientEnd, header)
		_ = clientEnd.Close()
		first <- header
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn, err := DialHarnessEnrollmentConn(ctx, serverEnd, &tls.Config{RootCAs: pki.roots}, harnessDaemonName)
	if conn != nil || err == nil {
		t.Fatalf("the server end gave a HarnessEnrollmentClientConn, %v", err)
	}
	if header := <-first; header[0] != 0x16 {
		t.Fatalf("the dial given the server end sent %x, not the start of a TLS handshake record", header)
	}

	cases := []struct {
		name string
		conn *HarnessEnrollmentClientConn
	}{
		{name: "no connection", conn: nil},
		{name: "the zero connection, the one value that code outside this package can build", conn: &HarnessEnrollmentClientConn{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			signed, err := SignHarnessEnrollmentProof(key, harnessTestEnrollment, harnessTestBroker, c.conn, harnessTestClaim, target, time.Now())
			if signed != "" || err == nil || !strings.Contains(err.Error(), harnessRefusedConn) {
				t.Fatalf("signed %q, %v; want a refusal that says it %s", signed, err, harnessRefusedConn)
			}
		})
	}
}

func TestDialHarnessEnrollmentConnVerifiesTheServerEvenWhenTheConfigSkipsIt(t *testing.T) {
	t.Parallel()
	trusted := newHarnessPKI(t)
	unknown := newHarnessPKI(t)
	cfg := &tls.Config{RootCAs: trusted.roots, InsecureSkipVerify: true}
	refusal, served := harnessDialRefused(t, unknown.daemon, 0, cfg, harnessDaemonName)
	var verification *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	if !errors.As(refusal, &verification) || !errors.As(refusal, &authority) {
		t.Fatalf("refusal = %v; want the handshake to refuse a certificate from an unknown CA, though the config skips verification", refusal)
	}
	if served == nil {
		t.Fatal("the server completed its handshake with a client that refused its certificate")
	}
	if !cfg.InsecureSkipVerify || cfg.ServerName != "" || cfg.MinVersion != 0 {
		t.Fatal("the dial changed its caller's config rather than a clone")
	}
	refusal, _ = harnessDialRefused(t, unknown.daemon, 0, nil, harnessDaemonName)
	if !errors.As(refusal, &verification) {
		t.Fatalf("refusal with no config = %v; want the handshake to refuse the certificate", refusal)
	}
}

func TestDialHarnessEnrollmentConnVerifiesTheServerForTheConfiguredName(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	// The config names the server's own name, so only the serverName argument makes the names differ.
	cfg := &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName}
	refusal, served := harnessDialRefused(t, pki.daemon, 0, cfg, harnessHarnessName)
	var verification *tls.CertificateVerificationError
	var hostname x509.HostnameError
	if !errors.As(refusal, &verification) || !errors.As(refusal, &hostname) || hostname.Host != harnessHarnessName {
		t.Fatalf("refusal = %v; want the handshake to refuse the certificate for %q as one for %q", refusal, harnessDaemonName, harnessHarnessName)
	}
	if served == nil {
		t.Fatal("the server completed its handshake with a client that refused its certificate")
	}
}

func TestDialHarnessEnrollmentConnRefusesAnEmptyServerName(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	// A config that names the server cannot stand in for the configured name.
	cfg := &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName}
	refusal, served := harnessDialRefused(t, pki.daemon, 0, cfg, "")
	if refusal == nil || !strings.Contains(refusal.Error(), "needs a configured server name") {
		t.Fatalf("refusal = %v; want one that names the missing server name", refusal)
	}
	if served == nil {
		t.Fatal("the server completed a handshake with a dial that had no server name")
	}
}

func TestDialHarnessEnrollmentConnRefusesAServerThatStopsAtTLS12(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	// The config accepts TLS 1.2, so only the minimum version that the dial sets refuses the server.
	cfg := &tls.Config{RootCAs: pki.roots, MinVersion: tls.VersionTLS12}
	refusal, served := harnessDialRefused(t, pki.daemon, tls.VersionTLS12, cfg, harnessDaemonName)
	if refusal == nil || !strings.Contains(refusal.Error(), "protocol version") {
		t.Fatalf("refusal = %v; want the handshake to find no TLS version in common", refusal)
	}
	if served == nil {
		t.Fatal("the server completed a TLS 1.2 handshake with the dial")
	}
}

func TestDialHarnessEnrollmentConnChecksTheServerCertificateAtTheRealTime(t *testing.T) {
	t.Parallel()
	now := time.Now()
	expired := newHarnessPKIValid(t, now.Add(-3*time.Hour), now.Add(-time.Hour))
	// The config's clock reads a time inside the certificates' validity, so only the real time that
	// the dial checks at refuses them.
	cfg := &tls.Config{RootCAs: expired.roots, Time: func() time.Time { return now.Add(-2 * time.Hour) }}
	refusal, served := harnessDialRefused(t, expired.daemon, 0, cfg, harnessDaemonName)
	var verification *tls.CertificateVerificationError
	var invalid x509.CertificateInvalidError
	if !errors.As(refusal, &verification) || !errors.As(refusal, &invalid) || invalid.Reason != x509.Expired {
		t.Fatalf("refusal = %v; want the handshake to refuse the expired certificate, though the config's clock reads a time when it was valid", refusal)
	}
	if served == nil {
		t.Fatal("the server completed its handshake with a client that refused its certificate")
	}
	if cfg.Time == nil {
		t.Fatal("the dial changed its caller's config rather than a clone")
	}
}

func TestDialHarnessEnrollmentConnWritesNoKeyLog(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	serverRaw, clientRaw := harnessLoopback(t)
	_, served := harnessServe(t, serverRaw, harnessServerConfig(pki.daemon))
	var keyLog strings.Builder
	cfg := &tls.Config{RootCAs: pki.roots, KeyLogWriter: &keyLog}
	client, err := DialHarnessEnrollmentConn(t.Context(), clientRaw, cfg, harnessDaemonName)
	if err != nil {
		t.Fatalf("dial %s: %v", harnessDaemonName, err)
	}
	t.Cleanup(func() { _ = client.Conn().Close() })
	if err := harnessServed(t, served); err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	if keyLog.Len() != 0 {
		t.Fatalf("the dial wrote %d bytes of the connection's secrets to the config's key log; want none", keyLog.Len())
	}
	if cfg.KeyLogWriter == nil {
		t.Fatal("the dial changed its caller's config rather than a clone")
	}
}

func TestSignHarnessEnrollmentProofRefusesTheNonceOfAnotherConnection(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pki := newHarnessPKI(t)
	_, connA := harnessDial(t, pki)
	_, connB := harnessDial(t, pki)
	nonceA := harnessNonce(t, connA.Conn(), harnessTestClaim)
	nonceB := harnessNonce(t, connB.Conn(), harnessTestClaim)
	if nonceA == nonceB {
		t.Fatalf("connections A and B have the same nonce %q", nonceA)
	}
	swapped := harnessSwapCase(nonceA)
	if swapped == nonceA {
		t.Fatalf("connection A's nonce %q has no letter, so its case cannot change", nonceA)
	}
	now := time.Now()
	for _, own := range []struct {
		conn  *HarnessEnrollmentClientConn
		nonce string
	}{{conn: connA, nonce: nonceA}, {conn: connB, nonce: nonceB}} {
		if signed, err := SignHarnessEnrollmentProof(key, harnessTestEnrollment, harnessTestBroker, own.conn, harnessTestClaim, harnessTarget(harnessTestBroker, harnessTestClaim, own.nonce), now); err != nil || signed == "" {
			t.Fatalf("a connection's own target was refused, so no case below shows its own refusal: %v", err)
		}
	}
	cases := []struct {
		name  string
		nonce string
	}{
		{name: "connection B's nonce", nonce: nonceB},
		{name: "connection A's nonce in another case", nonce: swapped},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := harnessTarget(harnessTestBroker, harnessTestClaim, c.nonce)
			signed, err := SignHarnessEnrollmentProof(key, harnessTestEnrollment, harnessTestBroker, connA, harnessTestClaim, target, now)
			if signed != "" || err == nil || !strings.Contains(err.Error(), "does not name this broker, claim and connection") {
				t.Fatalf("connection A signed %q for %s, %v; want a refusal", signed, target, err)
			}
		})
	}
}

func TestHarnessEnrollmentNonceIsTheConnectionsExporterForTheLiteralLabel(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	server, client := harnessDial(t, pki)
	for _, claim := range []string{harnessTestClaim, "legion-demo-reviewer"} {
		exported := harnessExport(t, client.Conn(), claim)
		want := base64.RawURLEncoding.EncodeToString(exported)
		atClient := harnessNonce(t, client.Conn(), claim)
		atServer := harnessNonce(t, server, claim)
		if atClient != want || atServer != want || len(want) != 43 {
			t.Fatalf("nonce for %q = %q at the client and %q at the server; want %q, the connection's keying material for the literal label",
				claim, atClient, atServer, want)
		}
	}
	if harnessNonce(t, server, harnessTestClaim) == harnessNonce(t, server, "legion-demo-reviewer") {
		t.Fatal("two claims gave one connection the same nonce")
	}
	_, other := harnessDial(t, pki)
	if harnessNonce(t, other.Conn(), harnessTestClaim) == harnessNonce(t, client.Conn(), harnessTestClaim) {
		t.Fatal("two connections gave one claim the same nonce")
	}
}

func TestHarnessEnrollmentNonceRefusesTLS12AnIncompleteHandshakeNoConnectionAndABadClaim(t *testing.T) {
	t.Parallel()
	pki := newHarnessPKI(t)
	clientCfg := &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	server12, client12 := harnessPair(t, harnessServerConfig(pki.daemon), clientCfg)
	if state := client12.ConnectionState(); state.Version != tls.VersionTLS12 || !state.HandshakeComplete {
		t.Fatalf("the fixture did not complete a TLS 1.2 handshake: %#x %v", state.Version, state.HandshakeComplete)
	}
	state12 := client12.ConnectionState()
	if _, err := state12.ExportKeyingMaterial(harnessLiteralLabel, []byte(harnessTestClaim), 32); err != nil {
		t.Fatalf("the TLS 1.2 fixture exports no keying material, so it cannot show the version refusal: %v", err)
	}
	_, tls13 := harnessDial(t, pki)
	unstartedEnd, peerEnd := net.Pipe()
	t.Cleanup(func() {
		_ = unstartedEnd.Close()
		_ = peerEnd.Close()
	})
	unstarted := tls.Client(unstartedEnd, &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName, MinVersion: tls.VersionTLS13})
	const (
		byConn      = "has no TLS connection"
		byHandshake = "whose handshake is complete"
		byVersion   = "needs TLS 1.3"
		byClaim     = "needs a claim that matches"
	)
	cases := []struct {
		name  string
		conn  *tls.Conn
		claim string
		why   string
	}{
		{name: "no connection", conn: nil, claim: harnessTestClaim, why: byConn},
		{name: "a connection whose handshake has not run", conn: unstarted, claim: harnessTestClaim, why: byHandshake},
		{name: "the client end of a TLS 1.2 connection", conn: client12, claim: harnessTestClaim, why: byVersion},
		{name: "the server end of a TLS 1.2 connection", conn: server12, claim: harnessTestClaim, why: byVersion},
		{name: "a claim in upper case", conn: tls13.Conn(), claim: "Legion-Demo-Implementer", why: byClaim},
		{name: "an empty claim", conn: tls13.Conn(), claim: "", why: byClaim},
		{name: "a claim of 129 characters", conn: tls13.Conn(), claim: "a" + strings.Repeat("b", 128), why: byClaim},
		{name: "a claim that names a path", conn: tls13.Conn(), claim: "legion/../demo", why: byClaim},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			nonce, err := HarnessEnrollmentNonce(c.conn, c.claim)
			if nonce != "" || err == nil || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("nonce = %q, %v; want a refusal that says it %s", nonce, err, c.why)
			}
		})
	}
	if _, err := HarnessEnrollmentNonce(tls13.Conn(), "a"+strings.Repeat("b", 127)); err != nil {
		t.Fatalf("a claim of 128 characters was refused: %v", err)
	}
}

func TestHarnessEnrollmentTargetIsTheURLTheSignerSigns(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pki := newHarnessPKI(t)
	server, client := harnessDial(t, pki)
	exported := harnessExport(t, client.Conn(), harnessTestClaim)
	nonce := base64.RawURLEncoding.EncodeToString(exported)
	// The route is written out, so that a change of the package's route fails this test rather
	// than being followed by it.
	for _, c := range []struct{ broker, want string }{
		{harnessTestBroker, "https://broker.example/v1/harness-enrollments/legion-demo-implementer/" + nonce},
		{harnessTestBroker + "//", "https://broker.example/v1/harness-enrollments/legion-demo-implementer/" + nonce},
		{"https://Broker.Example:8443", "https://Broker.Example:8443/v1/harness-enrollments/legion-demo-implementer/" + nonce},
	} {
		for end, conn := range map[string]*tls.Conn{"client": client.Conn(), "server": server} {
			got, err := HarnessEnrollmentTarget(c.broker, conn, harnessTestClaim)
			if err != nil || got != c.want {
				t.Fatalf("the target for %q at the %s end = %q, %v; want %q", c.broker, end, got, err, c.want)
			}
		}
		signed, err := SignHarnessEnrollmentProof(key, harnessTestEnrollment, c.broker, client, harnessTestClaim, c.want, time.Now())
		if err != nil || signed == "" {
			t.Fatalf("the signer refused the target HarnessEnrollmentTarget gave for %q: %v", c.broker, err)
		}
	}

	_, client12 := harnessPair(t, harnessServerConfig(pki.daemon), &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12})
	const (
		byBroker = "needs a configured HTTPS broker URL"
		byClaim  = "needs a valid claim"
		byNonce  = "has no nonce for its connection"
	)
	cases := []struct {
		name   string
		broker string
		conn   *tls.Conn
		claim  string
		why    string
	}{
		{name: "no broker", broker: "", conn: client.Conn(), claim: harnessTestClaim, why: byBroker},
		{name: "a plain HTTP broker", broker: "http://broker.example", conn: client.Conn(), claim: harnessTestClaim, why: byBroker},
		{name: "a broker with a path", broker: harnessTestBroker + "/cipher", conn: client.Conn(), claim: harnessTestClaim, why: byBroker},
		{name: "a broker with a user", broker: "https://user@broker.example", conn: client.Conn(), claim: harnessTestClaim, why: byBroker},
		{name: "a broker with a query", broker: harnessTestBroker + "?claim=legion-demo-reviewer", conn: client.Conn(), claim: harnessTestClaim, why: byBroker},
		{name: "a claim in upper case", broker: harnessTestBroker, conn: client.Conn(), claim: "Legion-Demo-Implementer", why: byClaim},
		{name: "a claim that names a path", broker: harnessTestBroker, conn: client.Conn(), claim: "legion/../demo", why: byClaim},
		{name: "no connection", broker: harnessTestBroker, conn: nil, claim: harnessTestClaim, why: byNonce},
		{name: "a TLS 1.2 connection", broker: harnessTestBroker, conn: client12, claim: harnessTestClaim, why: byNonce},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target, err := HarnessEnrollmentTarget(c.broker, c.conn, c.claim)
			if target != "" || err == nil || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("target = %q, %v; want a refusal that says it %s", target, err, c.why)
			}
		})
	}
}

func TestSignHarnessEnrollmentProofRefusesAndSignsNothingForAnyOtherTarget(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	pki := newHarnessPKI(t)
	_, conn := harnessDial(t, pki)
	nonce := harnessNonce(t, conn.Conn(), harnessTestClaim)
	otherClaimNonce := harnessNonce(t, conn.Conn(), "legion-demo-reviewer")
	exported := harnessExport(t, conn.Conn(), harnessTestClaim)
	_, tls12 := harnessPair(t, harnessServerConfig(pki.daemon), &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName, MaxVersion: tls.VersionTLS12})
	_, unverified := harnessPair(t, harnessServerConfig(pki.daemon), &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	unstartedEnd, peerEnd := net.Pipe()
	t.Cleanup(func() {
		_ = unstartedEnd.Close()
		_ = peerEnd.Close()
	})
	unstarted := tls.Client(unstartedEnd, &tls.Config{RootCAs: pki.roots, ServerName: harnessDaemonName, MinVersion: tls.VersionTLS13})
	valid := harnessSignInput{
		key:          key,
		enrollmentID: harnessTestEnrollment,
		broker:       harnessTestBroker,
		conn:         conn,
		claim:        harnessTestClaim,
		target:       harnessTarget(harnessTestBroker, harnessTestClaim, nonce),
	}
	now := time.Now()
	if signed, err := valid.sign(now); err != nil || signed == "" {
		t.Fatalf("the valid input was refused, so no case below shows its own refusal: %v", err)
	}
	const (
		byTarget = "does not name this broker, claim and connection"
		byClaim  = "needs a valid claim"
		byBroker = "needs a configured HTTPS broker URL"
		byKey    = "needs a live enrollment and its key"
	)
	cases := []struct {
		name   string
		why    string
		change func(*harnessSignInput)
	}{
		{name: "a made-up nonce", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, strings.Repeat("_", 42)+"8")
		}},
		{name: "the nonce of another claim on this connection", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, otherClaimNonce)
		}},
		{name: "another path", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTestBroker + "/v1/harness-enrollment/" + harnessTestClaim + "/" + nonce
		}},
		{name: "another route", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTestBroker + "/v1/enrollments/" + harnessTestClaim + "/" + nonce
		}},
		{name: "another host", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget("https://other.example", harnessTestClaim, nonce)
		}},
		{name: "another port", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker+":8443", harnessTestClaim, nonce)
		}},
		{name: "the broker's default port in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker+":443", harnessTestClaim, nonce)
		}},
		{name: "the broker's host in another case in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.broker = "https://Broker.Example"
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, nonce)
		}},
		{name: "the broker's port left out of the target", why: byTarget, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + ":8443"
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, nonce)
		}},
		{name: "another scheme in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget("http://broker.example", harnessTestClaim, nonce)
		}},
		{name: "another claim in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, "legion-demo-reviewer", nonce)
		}},
		{name: "a padded nonce", why: byTarget, change: func(in *harnessSignInput) {
			in.target += "="
		}},
		{name: "a hex nonce", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, hex.EncodeToString(exported))
		}},
		{name: "a nonce with a trailing slash", why: byTarget, change: func(in *harnessSignInput) {
			in.target += "/"
		}},
		{name: "a target with a query", why: byTarget, change: func(in *harnessSignInput) {
			in.target += "?claim=legion-demo-reviewer"
		}},
		{name: "a target with a fragment", why: byTarget, change: func(in *harnessSignInput) {
			in.target += "#proof"
		}},
		{name: "a claim in upper case", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = "Legion-Demo-Implementer"
			in.target = harnessTarget(harnessTestBroker, in.claim, nonce)
		}},
		{name: "an empty claim", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = ""
			in.target = harnessTarget(harnessTestBroker, in.claim, nonce)
		}},
		{name: "a claim of 129 characters", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = "a" + strings.Repeat("b", 128)
			in.target = harnessTarget(harnessTestBroker, in.claim, nonce)
		}},
		{name: "a claim that names a path", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = "legion/../demo"
			in.target = harnessTarget(harnessTestBroker, in.claim, nonce)
		}},
		{name: "a plain HTTP broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "http://broker.example"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with a path", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "/cipher/"
			in.target = harnessTarget(harnessTestBroker+"/cipher", harnessTestClaim, nonce)
		}},
		{name: "a broker with an escaped path", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "/%2F"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with a query", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "?tenant=demo"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with an empty query", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "?"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with a fragment", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "#top"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with an empty fragment", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "#"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with user info", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "https://operator@broker.example"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a relative broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "/broker"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a broker with no host", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "https:///cipher"
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "an empty broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = ""
			in.target = harnessTarget(in.broker, harnessTestClaim, nonce)
		}},
		{name: "a connection whose handshake has not run", why: "handshake is not complete", change: func(in *harnessSignInput) {
			in.conn = &HarnessEnrollmentClientConn{conn: unstarted, serverName: harnessDaemonName}
		}},
		{name: "a TLS 1.2 connection", why: "negotiated TLS 1.2, not TLS 1.3", change: func(in *harnessSignInput) {
			in.conn = &HarnessEnrollmentClientConn{conn: tls12, serverName: harnessDaemonName}
		}},
		{name: "a connection that verified no server certificate", why: "no verified certificate chain", change: func(in *harnessSignInput) {
			in.conn = &HarnessEnrollmentClientConn{conn: unverified, serverName: harnessDaemonName}
		}},
		{name: "a connection verified for another name", why: "is not valid for", change: func(in *harnessSignInput) {
			in.conn = &HarnessEnrollmentClientConn{conn: conn.Conn(), serverName: harnessHarnessName}
		}},
		{name: "no key", why: byKey, change: func(in *harnessSignInput) {
			in.key = nil
		}},
		{name: "no enrollment id", why: byKey, change: func(in *harnessSignInput) {
			in.enrollmentID = ""
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := valid
			c.change(&in)
			signed, err := in.sign(now)
			if signed != "" {
				t.Fatalf("signed %q for broker %q, claim %q and target %q", signed, in.broker, in.claim, in.target)
			}
			if err == nil || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("refusal = %v, want one that %s", err, c.why)
			}
		})
	}
}
