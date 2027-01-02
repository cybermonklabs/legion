package cipher

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	harnessTestClaim = "legion-example-example-1-implementer"
	harnessTestProof = "synthetic signed proof"
	harnessTestToken = "demo-daemon-fixture"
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
		{status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED"},
		{status: http.StatusForbidden, code: "PERSON_ACCOUNT"},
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
	if sent := len(stub.seen()); sent != 0 {
		t.Fatalf("the daemon sent %d requests that it should have refused itself", sent)
	}
	if _, err := client.VerifyHarnessLauncherEnrollment(t.Context(), harnessTestClaim, harnessTestNonce, harnessTestProof); err != nil {
		t.Fatal(err)
	}
	if sent := len(stub.seen()); sent != 1 {
		t.Fatalf("the broker stub counted %d requests for one verification, so its count of 0 above proves nothing", sent)
	}
}
