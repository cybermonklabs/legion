package cipher

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	harnessTestClaim      = "legion-example-example-1-implementer"
	harnessTestProof      = "synthetic signed proof"
	harnessTestToken      = "demo-daemon-fixture"
	harnessTestDaemonName = "daemon.test"
)

var harnessTestNonce = strings.Repeat("A", 43)

func harnessTestEnrollment() HarnessLauncherEnrollment {
	return HarnessLauncherEnrollment{
		Claim:          harnessTestClaim,
		EnrollmentID:   "enrollment",
		PodUID:         "pod",
		Issuer:         "https://issuer.example",
		ServiceAccount: "system:serviceaccount:example:harness",
		KeyThumbprint:  "fingerprint",
		Epoch:          17,
	}
}

type harnessLauncherRequest struct {
	method        string
	requestURI    string
	authorization string
	proofs        []string
	contentType   string
	length        int64
	body          []byte
}

type harnessLauncherBrokerStub struct {
	mu       sync.Mutex
	requests []harnessLauncherRequest
	answer   func(http.ResponseWriter, *http.Request)
}

func newHarnessLauncherBroker(t *testing.T, answer func(http.ResponseWriter, *http.Request)) (*harnessLauncherBrokerStub, *Client) {
	t.Helper()
	stub := &harnessLauncherBrokerStub{answer: answer}
	server := httptest.NewTLSServer(http.HandlerFunc(stub.serve))
	t.Cleanup(server.Close)
	return stub, &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, harnessTestToken)}
}

func (s *harnessLauncherBrokerStub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		body = []byte("unreadable body: " + err.Error())
	}
	seen := harnessLauncherRequest{
		method:        r.Method,
		requestURI:    r.RequestURI,
		authorization: r.Header.Get("Authorization"),
		proofs:        slices.Clone(r.Header.Values("Proof")),
		contentType:   r.Header.Get("Content-Type"),
		length:        r.ContentLength,
		body:          body,
	}
	s.mu.Lock()
	s.requests = append(s.requests, seen)
	s.mu.Unlock()
	s.answer(w, r)
}

func (s *harnessLauncherBrokerStub) seen() []harnessLauncherRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func TestHarnessLauncherVerificationUsesTheExactBrokerClaimAndConnection(t *testing.T) {
	t.Parallel()
	otherNonce := "B" + harnessTestNonce[1:]
	incompleteNonce := strings.Repeat("C", 42) + "A"
	route := "/v1/harness-enrollments/" + harnessTestClaim + "/"
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the daemon sent a harness proof or credential to a redirected URL")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(redirect.Close)
	stub, client := newHarnessLauncherBroker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case route + harnessTestNonce:
			_ = json.NewEncoder(w).Encode(harnessTestEnrollment())
		case route + incompleteNonce:
			missing := harnessTestEnrollment()
			missing.PodUID = ""
			_ = json.NewEncoder(w).Encode(missing)
		case route + otherNonce:
			http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected broker path %q", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	want := client.URL + route + harnessTestNonce
	proofURL, err := client.HarnessLauncherProofURL(harnessTestClaim, harnessTestNonce)
	if err != nil || proofURL != want {
		t.Fatalf("proof target = %q, %v; want %q", proofURL, err, want)
	}
	got, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof)
	if err != nil || got != harnessTestEnrollment() {
		t.Fatalf("verified enrollment = %+v, %v", got, err)
	}
	requests := stub.seen()
	if len(requests) != 1 {
		t.Fatalf("the daemon sent %d requests, want 1", len(requests))
	}
	sent := requests[0]
	if sent.method != http.MethodPost || sent.requestURI != "/v1/harness-enrollments/"+harnessTestClaim+"/"+harnessTestNonce {
		t.Fatalf("the daemon asked %s %q", sent.method, sent.requestURI)
	}
	if sent.authorization != "Bearer "+harnessTestToken || len(sent.proofs) != 1 || sent.proofs[0] != harnessTestProof {
		t.Fatalf("the request carried Authorization %q and Proof %q, not the daemon's bearer and the one relayed proof",
			sent.authorization, sent.proofs)
	}
	if len(sent.body) != 0 || sent.length != 0 || sent.contentType != "" {
		t.Fatalf("the daemon sent a body: %q, length %d, type %q", sent.body, sent.length, sent.contentType)
	}
	escapedTarget := "/v1/harness%2Denrollments/" + harnessTestClaim + "/" + harnessTestNonce + "?"
	controlRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, client.URL+escapedTarget, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	controlRequest.Header.Set("Content-Type", "application/json")
	controlRequest.Header["Proof"] = []string{harnessTestProof, harnessTestProof}
	control, err := client.HTTP.Do(controlRequest)
	if err != nil {
		t.Fatal(err)
	}
	_ = control.Body.Close()
	if withControl := stub.seen(); len(withControl) != 2 || string(withControl[1].body) != "{}" || withControl[1].contentType != "application/json" ||
		withControl[1].requestURI != escapedTarget || len(withControl[1].proofs) != 2 {
		t.Fatal("the broker stub does not see a request body, the raw request target or each Proof value, so the checks above prove nothing")
	}
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, otherNonce, harnessTestProof); err == nil {
		t.Fatal("the daemon accepted a redirected enrollment check")
	}
	missing, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, incompleteNonce, harnessTestProof)
	if err == nil || !strings.Contains(err.Error(), "verified harness enrollment is incomplete") || missing != (HarnessLauncherEnrollment{}) {
		t.Fatal("a valid verifier credential substituted for the missing verified service workload identity")
	}
	if _, err := client.HarnessLauncherProofURL(harnessTestClaim, "caller-chosen-path/../../elsewhere"); err == nil {
		t.Fatal("a noncanonical connection nonce entered the proof target")
	}
}

func TestHarnessLauncherProofURLRefusesABadClaimNonceOrBroker(t *testing.T) {
	t.Parallel()
	const broker = "https://broker.example"
	accepted := []struct {
		broker string
		claim  string
		nonce  string
		want   string
	}{
		{broker: broker, claim: harnessTestClaim, nonce: harnessTestNonce, want: "https://broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce},
		{broker: broker + "//", claim: harnessTestClaim, nonce: harnessTestNonce, want: "https://broker.example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce},
		{broker: broker, claim: "a" + strings.Repeat("b", 127), nonce: strings.Repeat("_", 42) + "8", want: "https://broker.example/v1/harness-enrollments/a" + strings.Repeat("b", 127) + "/" + strings.Repeat("_", 42) + "8"},
		{broker: "https://Broker.Example", claim: harnessTestClaim, nonce: harnessTestNonce, want: "https://Broker.Example/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce},
		{broker: "https://broker.example:8443", claim: harnessTestClaim, nonce: harnessTestNonce, want: "https://broker.example:8443/v1/harness-enrollments/" + harnessTestClaim + "/" + harnessTestNonce},
	}
	for _, c := range accepted {
		got, err := (&Client{URL: c.broker}).HarnessLauncherProofURL(c.claim, c.nonce)
		if err != nil || got != c.want {
			t.Fatalf("proof target for %q, %q, %q = %q, %v; want %q", c.broker, c.claim, c.nonce, got, err, c.want)
		}
	}
	const (
		byInput  = "invalid harness launcher claim or connection nonce"
		byBroker = "needs a configured HTTPS broker URL"
	)
	cases := []struct {
		name   string
		why    string
		broker string
		claim  string
		nonce  string
	}{
		{name: "a claim in upper case", why: byInput, broker: broker, claim: "Legion-Example-Implementer", nonce: harnessTestNonce},
		{name: "an empty claim", why: byInput, broker: broker, claim: "", nonce: harnessTestNonce},
		{name: "a claim that starts with a digit", why: byInput, broker: broker, claim: "1-implementer", nonce: harnessTestNonce},
		{name: "a claim of 129 characters", why: byInput, broker: broker, claim: "a" + strings.Repeat("b", 128), nonce: harnessTestNonce},
		{name: "a claim that names a path", why: byInput, broker: broker, claim: "legion/../implementer", nonce: harnessTestNonce},
		{name: "an empty nonce", why: byInput, broker: broker, claim: harnessTestClaim, nonce: ""},
		{name: "a nonce of 42 characters", why: byInput, broker: broker, claim: harnessTestClaim, nonce: strings.Repeat("A", 42)},
		{name: "a nonce of 44 characters", why: byInput, broker: broker, claim: harnessTestClaim, nonce: strings.Repeat("A", 44)},
		{name: "a padded nonce", why: byInput, broker: broker, claim: harnessTestClaim, nonce: strings.Repeat("A", 42) + "="},
		{name: "a nonce in the standard alphabet", why: byInput, broker: broker, claim: harnessTestClaim, nonce: "+" + strings.Repeat("A", 42)},
		{name: "a nonce with padding bits set", why: byInput, broker: broker, claim: harnessTestClaim, nonce: strings.Repeat("A", 42) + "B"},
		{name: "a nonce that names a path", why: byInput, broker: broker, claim: harnessTestClaim, nonce: "caller-chosen-path/../../elsewhere"},
		{name: "a plain HTTP broker", why: byBroker, broker: "http://broker.example", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with a path", why: byBroker, broker: broker + "/cipher/", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with an escaped path", why: byBroker, broker: broker + "/%2F", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with a query", why: byBroker, broker: broker + "?tenant=demo", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with an empty query", why: byBroker, broker: broker + "?", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with a fragment", why: byBroker, broker: broker + "#top", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a broker with user info", why: byBroker, broker: "https://operator@broker.example", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "a relative broker", why: byBroker, broker: "/broker", claim: harnessTestClaim, nonce: harnessTestNonce},
		{name: "no broker", why: byBroker, broker: "", claim: harnessTestClaim, nonce: harnessTestNonce},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := (&Client{URL: c.broker}).HarnessLauncherProofURL(c.claim, c.nonce)
			if got != "" || err == nil || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("proof target = %q, %v; want a refusal that says %q", got, err, c.why)
			}
		})
	}
}

func TestHarnessLauncherVerificationSurfacesEachRefusalWithItsCode(t *testing.T) {
	t.Parallel()
	refusals := []struct {
		status int
		code   string
	}{
		{status: http.StatusForbidden, code: "HARNESS_VERIFIER_NOT_LISTED"},
		{status: http.StatusBadRequest, code: "REQUEST_INVALID"},
		{status: http.StatusBadRequest, code: "PROOF_INVALID"},
		{status: http.StatusConflict, code: "PROOF_REPLAYED"},
		{status: http.StatusConflict, code: "PROOF_STALE"},
		{status: http.StatusGone, code: "ENROLLMENT_NOT_LIVE"},
		{status: http.StatusGone, code: "ENROLLMENT_NOT_A_POD"},
		{status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_EXPIRED"},
		{status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID"},
		{status: http.StatusUnauthorized, code: "ACCOUNT_TOKENS_OFF"},
		{status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_TOO_LONG_LIVED"},
		{status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED"},
		{status: http.StatusForbidden, code: "PERSON_ACCOUNT"},
		{status: http.StatusForbidden, code: "service_ended"},
		{status: http.StatusTooManyRequests, code: "RATE_LIMITED"},
		{status: http.StatusServiceUnavailable, code: "ISSUER_UNAVAILABLE"},
		{status: http.StatusServiceUnavailable, code: "DATABASE_UNAVAILABLE"},
		{status: http.StatusServiceUnavailable, code: "ROSTER_UNAVAILABLE"},
	}
	for _, refused := range refusals {
		t.Run(refused.code, func(t *testing.T) {
			t.Parallel()
			message := "the broker refused with " + refused.code
			stub, client := newHarnessLauncherBroker(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(refused.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": refused.code, "error": message})
			})
			got, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != refused.status || apiErr.Code != refused.code || apiErr.Message != message {
				t.Fatalf("refusal = %v, want %d %s", err, refused.status, refused.code)
			}
			if sent := len(stub.seen()); got != (HarnessLauncherEnrollment{}) || sent != 1 {
				t.Fatalf("the refusal gave the enrollment %+v after %d requests", got, sent)
			}
		})
	}
}

func TestHarnessLauncherVerificationRefusesAnIncompleteAnswerOrOneForAnotherClaim(t *testing.T) {
	t.Parallel()
	answer := func(change func(*HarnessLauncherEnrollment)) string {
		e := harnessTestEnrollment()
		change(&e)
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	complete := answer(func(*HarnessLauncherEnrollment) {})
	atBound := complete + strings.Repeat(" ", answerBytes-len(complete))
	pastBound := atBound + " "
	if len(atBound) != answerBytes || !json.Valid([]byte(pastBound)) {
		t.Fatal("the padded answers do not sit on either side of the daemon's read bound as valid JSON, so the bound cases prove nothing")
	}
	for _, body := range []string{complete, atBound} {
		_, client := newHarnessLauncherBroker(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})
		if got, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err != nil || got != harnessTestEnrollment() {
			t.Fatalf("the complete answer of %d bytes was refused, so no case below shows its own refusal: %+v, %v", len(body), got, err)
		}
	}
	cases := []struct {
		name string
		body string
	}{
		{name: "another claim", body: answer(func(e *HarnessLauncherEnrollment) { e.Claim = "legion-example-example-1-reviewer" })},
		{name: "no claim", body: answer(func(e *HarnessLauncherEnrollment) { e.Claim = "" })},
		{name: "no enrollment id", body: answer(func(e *HarnessLauncherEnrollment) { e.EnrollmentID = "" })},
		{name: "no pod uid", body: answer(func(e *HarnessLauncherEnrollment) { e.PodUID = "" })},
		{name: "no issuer", body: answer(func(e *HarnessLauncherEnrollment) { e.Issuer = "" })},
		{name: "no service account", body: answer(func(e *HarnessLauncherEnrollment) { e.ServiceAccount = "" })},
		{name: "no key thumbprint", body: answer(func(e *HarnessLauncherEnrollment) { e.KeyThumbprint = "" })},
		{name: "epoch 0", body: answer(func(e *HarnessLauncherEnrollment) { e.Epoch = 0 })},
		{name: "an epoch past the largest signed 64-bit number", body: answer(func(e *HarnessLauncherEnrollment) { e.Epoch = math.MaxInt64 + 1 })},
		{name: "a body that is not JSON", body: "verified"},
		{name: "an empty body", body: ""},
		{name: "a complete answer padded one byte past the bound the daemon reads", body: pastBound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, client := newHarnessLauncherBroker(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, c.body)
			})
			got, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof)
			if err == nil || !strings.Contains(err.Error(), "incomplete or names another claim") || got != (HarnessLauncherEnrollment{}) {
				t.Fatalf("answer %.80q gave %+v, %v; want a refusal", c.body, got, err)
			}
		})
	}
}

func TestHarnessLauncherVerificationSendsNothingWithoutAProofTokenOrCanonicalTarget(t *testing.T) {
	t.Parallel()
	stub, client := newHarnessLauncherBroker(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(harnessTestEnrollment())
	})
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, ""); err == nil || !strings.Contains(err.Error(), "sent no enrollment proof") {
		t.Fatalf("an empty proof = %v", err)
	}
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), "Legion-Example-Implementer", harnessTestNonce, harnessTestProof); err == nil {
		t.Fatal("a claim in upper case was sent for verification")
	}
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, "caller-chosen-path/../../elsewhere", harnessTestProof); err == nil {
		t.Fatal("a noncanonical connection nonce was sent for verification")
	}
	missingToken := &Client{URL: client.URL, HTTP: client.HTTP, TokenFile: filepath.Join(t.TempDir(), "missing")}
	if _, err := missingToken.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err == nil {
		t.Fatal("the daemon verified with no ServiceAccount token")
	}
	emptyToken := &Client{URL: client.URL, HTTP: client.HTTP, TokenFile: tokenFile(t, "")}
	if _, err := emptyToken.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err == nil {
		t.Fatal("the daemon verified with an empty ServiceAccount token")
	}
	stubHost := strings.TrimPrefix(client.URL, "https://")
	toStub := &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		routed := r.Clone(r.Context())
		routed.URL.Scheme, routed.URL.Host = "https", stubHost
		return client.HTTP.Transport.RoundTrip(routed)
	})}
	noBroker := &Client{HTTP: toStub, TokenFile: tokenFile(t, harnessTestToken)}
	if _, err := noBroker.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err == nil || !strings.Contains(err.Error(), "needs a configured HTTPS broker URL") {
		t.Fatalf("a daemon with no broker URL = %v, want a refusal that names the broker URL", err)
	}
	if sent := len(stub.seen()); sent != 0 {
		t.Fatalf("the daemon sent %d requests that it should have refused itself", sent)
	}
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err != nil {
		t.Fatal(err)
	}
	if sent := len(stub.seen()); sent != 1 {
		t.Fatalf("the broker stub counted %d requests for one verification, so its count of 0 above proves nothing", sent)
	}
	anyBroker := &Client{URL: "https://broker.example", HTTP: toStub, TokenFile: tokenFile(t, harnessTestToken)}
	if _, err := anyBroker.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err != nil {
		t.Fatal(err)
	}
	if sent := len(stub.seen()); sent != 2 {
		t.Fatalf("the broker stub counted %d requests after one more sent through the transport that reaches it for any broker URL, so the daemon with no broker URL may have sent one it could not see", sent)
	}
}

// harnessLauncherTLS opens a TLS 1.3 connection over loopback, as a harness launcher opens one to
// its daemon. The daemon end serves a certificate for harnessTestDaemonName from a test CA, and the
// harness end is the client end that cipherclient dials and verifies for that CA and name.
func harnessLauncherTLS(t *testing.T) (*tls.Conn, *cipherclient.HarnessEnrollmentClientConn) {
	t.Helper()
	caKey, leafKey := mustTestKey(t), mustTestKey(t)
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "harness launcher test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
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
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: harnessTestDaemonName},
		DNSNames:     []string{harnessTestDaemonName},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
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
	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	got := <-accepts
	if got.err != nil {
		t.Fatal(got.err)
	}
	daemon := tls.Server(got.conn, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}})
	t.Cleanup(func() { _ = daemon.Close() })
	ctx := t.Context()
	served := make(chan error, 1)
	go func() { served <- daemon.HandshakeContext(ctx) }()
	harness, err := cipherclient.DialHarnessEnrollmentConn(t.Context(), raw, &tls.Config{RootCAs: roots}, harnessTestDaemonName)
	if err != nil {
		t.Fatalf("the harness dialled no verified connection to %s: %v", harnessTestDaemonName, err)
	}
	t.Cleanup(func() { _ = harness.Conn().Close() })
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("the daemon's handshake: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon's handshake did not end within 10s of the harness's dial")
	}
	return daemon, harness
}

func TestAHarnessSignsTheDaemonsChallengeOnlyForTheSameBrokerURL(t *testing.T) {
	t.Parallel()
	key := mustTestKey(t)
	// Each end derives the nonce of one real TLS 1.3 connection itself: the daemon on its server end,
	// and the harness on the client end that cipherclient dialled and verified.
	daemonConn, harnessConn := harnessLauncherTLS(t)
	nonce, err := cipherclient.HarnessEnrollmentNonce(daemonConn, harnessTestClaim)
	if err != nil {
		t.Fatalf("the daemon derived no nonce on its end of the connection: %v", err)
	}
	const broker = "https://broker.example"
	challenge := func(t *testing.T, daemonBroker string) string {
		t.Helper()
		target, err := (&Client{URL: daemonBroker}).HarnessLauncherProofURL(harnessTestClaim, nonce)
		if err != nil {
			t.Fatalf("the daemon with broker URL %q named no proof target: %v", daemonBroker, err)
		}
		return target
	}
	same := []struct {
		name   string
		daemon string
		pod    string
	}{
		{name: "the same URL", daemon: broker, pod: broker},
		{name: "a trailing slash at the daemon", daemon: broker + "/", pod: broker},
		{name: "a trailing slash at the pod", daemon: broker, pod: broker + "/"},
		{name: "the same mixed-case host at both", daemon: "https://Broker.Example", pod: "https://Broker.Example"},
		{name: "the same explicit port at both", daemon: broker + ":8443", pod: broker + ":8443"},
	}
	for _, c := range same {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := challenge(t, c.daemon)
			signed, err := cipherclient.SignHarnessEnrollmentProof(key, "enrollment", c.pod, harnessConn, harnessTestClaim, target, time.Now())
			if err != nil || signed == "" {
				t.Fatalf("the pod with broker URL %q refused the daemon's challenge %q: %v", c.pod, target, err)
			}
			_, payload := decodeCompactJWS(t, signed)
			if payload["htm"] != http.MethodPost || payload["htu"] != target || payload["eid"] != "enrollment" {
				t.Fatalf("the proof covers %v %v for %v, not POST %s for the enrollment", payload["htm"], payload["htu"], payload["eid"], target)
			}
		})
	}
	const (
		byTarget = "does not name this broker, claim and connection"
		byBroker = "needs a configured HTTPS broker URL"
	)
	other := []struct {
		name string
		pod  string
		why  string
	}{
		{name: "another host", pod: "https://other.example", why: byTarget},
		{name: "the same host in mixed case", pod: "https://Broker.Example", why: byTarget},
		{name: "the same host with an explicit port 443", pod: broker + ":443", why: byTarget},
		{name: "plain HTTP", pod: "http://broker.example", why: byBroker},
		{name: "an in-cluster service name", pod: "https://broker.default.svc.cluster.local", why: byTarget},
	}
	for _, c := range other {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := challenge(t, broker)
			signed, err := cipherclient.SignHarnessEnrollmentProof(key, "enrollment", c.pod, harnessConn, harnessTestClaim, target, time.Now())
			if signed != "" || err == nil || !strings.Contains(err.Error(), c.why) {
				t.Fatalf("the pod with broker URL %q answered the daemon's challenge %q with %q, %v; want a refusal that says %q", c.pod, target, signed, err, c.why)
			}
		})
	}
}
