package cipherclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
)

const (
	harnessTestBroker     = "https://broker.example"
	harnessTestClaim      = "legion-demo-implementer"
	harnessTestEnrollment = "enrollment-1"
	harnessTestServerName = "harness.example"
)

type harnessSignInput struct {
	key          *ecdsa.PrivateKey
	enrollmentID string
	broker       string
	claim        string
	target       string
	exporter     []byte
}

func (in harnessSignInput) sign(now time.Time) (string, error) {
	return SignHarnessEnrollmentProof(in.key, in.enrollmentID, in.broker, in.claim, in.target, in.exporter, now)
}

func harnessTarget(broker, claim string, exporter []byte) string {
	return broker + "/v1/harness-enrollments/" + claim + "/" + HarnessEnrollmentNonce(exporter)
}

func harnessCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: harnessTestServerName},
		DNSNames:              []string{harnessTestServerName},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

func harnessHandshake(t *testing.T, maxVersion uint16) (server, client tls.ConnectionState) {
	t.Helper()
	certificate, roots := harnessCertificate(t)
	serverEnd, clientEnd := net.Pipe()
	t.Cleanup(func() {
		_ = serverEnd.Close()
		_ = clientEnd.Close()
	})
	serverConn := tls.Server(serverEnd, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12, SessionTicketsDisabled: true})
	clientConn := tls.Client(clientEnd, &tls.Config{RootCAs: roots, ServerName: harnessTestServerName, MinVersion: tls.VersionTLS12, MaxVersion: maxVersion})
	served := make(chan error, 1)
	go func() { served <- serverConn.HandshakeContext(t.Context()) }()
	if err := clientConn.HandshakeContext(t.Context()); err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	if err := <-served; err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	return serverConn.ConnectionState(), clientConn.ConnectionState()
}

func harnessExporter(t *testing.T, state tls.ConnectionState, claim string) []byte {
	t.Helper()
	exporter, err := HarnessEnrollmentExporter(state, claim)
	if err != nil {
		t.Fatalf("exporter for %q: %v", claim, err)
	}
	return exporter
}

func TestHarnessEnrollmentExporterIsSharedByBothEndsOfOneTLS13Connection(t *testing.T) {
	t.Parallel()
	server, client := harnessHandshake(t, tls.VersionTLS13)
	if server.Version != tls.VersionTLS13 || client.Version != tls.VersionTLS13 || !server.HandshakeComplete || !client.HandshakeComplete {
		t.Fatalf("the fixture did not complete a TLS 1.3 handshake: server %#x %v, client %#x %v",
			server.Version, server.HandshakeComplete, client.Version, client.HandshakeComplete)
	}
	atServer := harnessExporter(t, server, harnessTestClaim)
	atClient := harnessExporter(t, client, harnessTestClaim)
	if len(atServer) != 32 || len(atClient) != 32 {
		t.Fatalf("exporter lengths = %d and %d, want 32", len(atServer), len(atClient))
	}
	if !bytes.Equal(atServer, atClient) {
		t.Fatal("the two ends of one connection derived different exporters for the same claim")
	}
	direct, err := client.ExportKeyingMaterial("EXPORTER-legion-harness-enrollment", []byte(harnessTestClaim), 32)
	if err != nil || !bytes.Equal(direct, atClient) {
		t.Fatalf("the exporter is not the connection's keying material for its label and claim: %v", err)
	}
	other := harnessExporter(t, client, "legion-demo-reviewer")
	if bytes.Equal(other, atClient) || !bytes.Equal(other, harnessExporter(t, server, "legion-demo-reviewer")) {
		t.Fatal("another claim did not derive its own exporter, shared by both ends")
	}
	_, secondClient := harnessHandshake(t, tls.VersionTLS13)
	if bytes.Equal(harnessExporter(t, secondClient, harnessTestClaim), atClient) {
		t.Fatal("two connections derived the same exporter for one claim")
	}
}

func TestHarnessEnrollmentExporterRefusesTLS12AndAnIncompleteHandshake(t *testing.T) {
	t.Parallel()
	server12, client12 := harnessHandshake(t, tls.VersionTLS12)
	if client12.Version != tls.VersionTLS12 || !client12.HandshakeComplete {
		t.Fatalf("the fixture did not complete a TLS 1.2 handshake: %#x %v", client12.Version, client12.HandshakeComplete)
	}
	if _, err := client12.ExportKeyingMaterial(HarnessEnrollmentExporterLabel, []byte(harnessTestClaim), 32); err != nil {
		t.Fatalf("the TLS 1.2 fixture exports no keying material, so it cannot show the version refusal: %v", err)
	}
	_, tls13 := harnessHandshake(t, tls.VersionTLS13)
	unstartedEnd, peerEnd := net.Pipe()
	t.Cleanup(func() {
		_ = unstartedEnd.Close()
		_ = peerEnd.Close()
	})
	unstarted := tls.Client(unstartedEnd, &tls.Config{ServerName: harnessTestServerName, MinVersion: tls.VersionTLS13}).ConnectionState()
	cases := []struct {
		name  string
		state tls.ConnectionState
		claim string
	}{
		{name: "the client end of a TLS 1.2 connection", state: client12, claim: harnessTestClaim},
		{name: "the server end of a TLS 1.2 connection", state: server12, claim: harnessTestClaim},
		{name: "a zero connection state", state: tls.ConnectionState{}, claim: harnessTestClaim},
		{name: "a TLS 1.3 state whose handshake is not complete", state: tls.ConnectionState{Version: tls.VersionTLS13}, claim: harnessTestClaim},
		{name: "a connection whose handshake has not run", state: unstarted, claim: harnessTestClaim},
		{name: "a claim in upper case", state: tls13, claim: "Legion-Demo-Implementer"},
		{name: "an empty claim", state: tls13, claim: ""},
		{name: "a claim of 129 characters", state: tls13, claim: "a" + strings.Repeat("b", 128)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			exporter, err := HarnessEnrollmentExporter(c.state, c.claim)
			if err == nil || exporter != nil {
				t.Fatalf("exporter = %x, %v; want a refusal", exporter, err)
			}
		})
	}
	if _, err := HarnessEnrollmentExporter(tls13, "a"+strings.Repeat("b", 127)); err != nil {
		t.Fatalf("a claim of 128 characters was refused: %v", err)
	}
}

func TestHarnessEnrollmentNonceIsUnpaddedBase64URL(t *testing.T) {
	t.Parallel()
	ordered := make([]byte, 32)
	for i := range ordered {
		ordered[i] = byte(i)
	}
	if got := HarnessEnrollmentNonce(ordered); got != "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8" {
		t.Fatalf("nonce of 0x00..0x1f = %q", got)
	}
	if got := HarnessEnrollmentNonce(bytes.Repeat([]byte{0xff}, 32)); got != strings.Repeat("_", 42)+"8" || len(got) != 43 {
		t.Fatalf("nonce of 32 0xff bytes = %q", got)
	}
}

func TestSignHarnessEnrollmentProofSignsItsOwnConnectionsTarget(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	_, client := harnessHandshake(t, tls.VersionTLS13)
	exporter := harnessExporter(t, client, harnessTestClaim)
	lookup := func(_ context.Context, id string) (proof.Enrollment, bool, error) {
		return proof.Enrollment{Thumbprint: thumbprint}, id == harnessTestEnrollment, nil
	}
	replay := func(context.Context, string, time.Time) (bool, error) { return true, nil }
	verifier := proof.Verifier{Skew: time.Minute, Lookup: lookup, Replay: replay}
	now := time.Now()
	route := "/v1/harness-enrollments/legion-demo-implementer/" + HarnessEnrollmentNonce(exporter)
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
			in := harnessSignInput{key: key, enrollmentID: harnessTestEnrollment, broker: c.broker, claim: harnessTestClaim, target: c.target, exporter: exporter}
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

func TestSignHarnessEnrollmentProofRefusesAndSignsNothingForAnyOtherTarget(t *testing.T) {
	t.Parallel()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	_, client := harnessHandshake(t, tls.VersionTLS13)
	_, otherConnection := harnessHandshake(t, tls.VersionTLS13)
	exporter := harnessExporter(t, client, harnessTestClaim)
	relayed := harnessExporter(t, otherConnection, harnessTestClaim)
	nonce := HarnessEnrollmentNonce(exporter)
	valid := harnessSignInput{
		key:          key,
		enrollmentID: harnessTestEnrollment,
		broker:       harnessTestBroker,
		claim:        harnessTestClaim,
		target:       harnessTarget(harnessTestBroker, harnessTestClaim, exporter),
		exporter:     exporter,
	}
	now := time.Now()
	if signed, err := valid.sign(now); err != nil || signed == "" {
		t.Fatalf("the valid input was refused, so no case below shows its own refusal: %v", err)
	}
	const (
		byTarget   = "does not name this broker, claim and connection"
		byClaim    = "needs a valid claim"
		byBroker   = "needs a configured HTTPS broker URL"
		byExporter = "needs the 32-byte exporter of its connection"
		byKey      = "needs a live enrollment and its key"
	)
	cases := []struct {
		name   string
		why    string
		change func(*harnessSignInput)
	}{
		{name: "a target built from another exporter", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, bytes.Repeat([]byte{0xff}, 32))
		}},
		{name: "a nonce relayed from another connection", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, relayed)
		}},
		{name: "another path", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTestBroker + "/v1/harness-enrollment/" + harnessTestClaim + "/" + nonce
		}},
		{name: "another route", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTestBroker + "/v1/enrollments/" + harnessTestClaim + "/" + nonce
		}},
		{name: "another host", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget("https://other.example", harnessTestClaim, exporter)
		}},
		{name: "another port", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker+":8443", harnessTestClaim, exporter)
		}},
		{name: "the broker's default port in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker+":443", harnessTestClaim, exporter)
		}},
		{name: "the broker's host in another case in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.broker = "https://Broker.Example"
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, exporter)
		}},
		{name: "the broker's port left out of the target", why: byTarget, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + ":8443"
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, exporter)
		}},
		{name: "another scheme in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget("http://broker.example", harnessTestClaim, exporter)
		}},
		{name: "another claim in the target", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTarget(harnessTestBroker, "legion-demo-reviewer", exporter)
		}},
		{name: "a padded nonce", why: byTarget, change: func(in *harnessSignInput) {
			in.target += "="
		}},
		{name: "a hex nonce", why: byTarget, change: func(in *harnessSignInput) {
			in.target = harnessTestBroker + "/v1/harness-enrollments/" + harnessTestClaim + "/" + hex.EncodeToString(exporter)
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
			in.target = harnessTarget(harnessTestBroker, in.claim, exporter)
		}},
		{name: "an empty claim", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = ""
			in.target = harnessTarget(harnessTestBroker, in.claim, exporter)
		}},
		{name: "a claim of 129 characters", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = "a" + strings.Repeat("b", 128)
			in.target = harnessTarget(harnessTestBroker, in.claim, exporter)
		}},
		{name: "a claim that names a path", why: byClaim, change: func(in *harnessSignInput) {
			in.claim = "legion/../demo"
			in.target = harnessTarget(harnessTestBroker, in.claim, exporter)
		}},
		{name: "a plain HTTP broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "http://broker.example"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with a path", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "/cipher/"
			in.target = harnessTarget(harnessTestBroker+"/cipher", harnessTestClaim, exporter)
		}},
		{name: "a broker with an escaped path", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "/%2F"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with a query", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "?tenant=demo"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with an empty query", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "?"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with a fragment", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "#top"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with an empty fragment", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = harnessTestBroker + "#"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with user info", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "https://operator@broker.example"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a relative broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "/broker"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "a broker with no host", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = "https:///cipher"
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "an empty broker", why: byBroker, change: func(in *harnessSignInput) {
			in.broker = ""
			in.target = harnessTarget(in.broker, harnessTestClaim, exporter)
		}},
		{name: "an exporter of 31 bytes", why: byExporter, change: func(in *harnessSignInput) {
			in.exporter = exporter[:31]
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, in.exporter)
		}},
		{name: "an exporter of 33 bytes", why: byExporter, change: func(in *harnessSignInput) {
			in.exporter = append(bytes.Clone(exporter), 0)
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, in.exporter)
		}},
		{name: "no exporter", why: byExporter, change: func(in *harnessSignInput) {
			in.exporter = nil
			in.target = harnessTarget(harnessTestBroker, harnessTestClaim, in.exporter)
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
