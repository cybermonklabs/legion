package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"authelia.com/provider/oauth2/storage"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	localTarget  = "https://relay.production.example/v1/submit"
	otherTarget  = "https://gateway.production.example/v1/submit"
	remoteOrigin = "https://actors.gateway.staging.example"
	remoteTarget = remoteOrigin + "/v1/messages%2Fbatch"
	actorToken   = "opaque-actor-token"
	accountToken = "cipher-listener-account-token"
	peerToken    = "google.header.payload"
	peerEmail    = "actorcheck@production-example.iam.gserviceaccount.com"
	peerAudience = "https://actorcheck.staging.example"
)

func TestLocalCheck(t *testing.T) {
	for _, tc := range []struct {
		name, method, target string
		status               int
		code                 string
	}{
		{"valid", "POST", localTarget, 200, ""},
		{"method", "GET", localTarget, 401, "invalid_proof"},
		{"url", "POST", "https://relay.production.example/v1/other", 401, "invalid_proof"},
		{"origin", "POST", otherTarget, 401, "invalid_proof"},
		{"unnamed_direction", "POST", remoteTarget, 403, "direction_not_allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCheckFixture(t)
			s := f.service(t, []string{"https://relay.production.example", "https://gateway.production.example"})
			in := f.prove(t, localTarget)
			in.Method, in.URL = tc.method, tc.target
			w := requestCheck(t, s.handler(false), in, "")
			if tc.status == 200 {
				assertIdentity(t, w, "cipher-actor:production")
			} else {
				assertRefusal(t, w, tc.status, tc.code)
			}
			if tc.status == 403 && f.lookups.Load() != 0 {
				t.Fatal("an unlisted origin reached Cipher")
			}
		})
	}
}

func TestLocalCheckEndsGenerationWithoutWaitingForCachedAnswer(t *testing.T) {
	f := newCheckFixture(t)
	h := f.service(t, []string{"https://relay.production.example"}).handler(false)
	assertIdentity(t, requestCheck(t, h, f.prove(t, localTarget), ""), "cipher-actor:production")
	f.ended.Store(true)
	assertRefusal(t, requestCheck(t, h, f.prove(t, localTarget), ""), 401, "BROKER_TOKEN_NOT_ACTIVE")
	if f.lookups.Load() != 2 {
		t.Fatalf("Cipher lookups = %d, want 2", f.lookups.Load())
	}
}

func TestInactiveTokensDoNotExhaustVerifierHop(t *testing.T) {
	f := newCheckFixture(t)
	h := f.service(t, []string{"https://relay.production.example"}).handler(false)
	good := f.prove(t, localTarget)
	const refused = 40
	results := make(chan *httptest.ResponseRecorder, refused)
	for i := range refused {
		in := good
		in.Token = "inactive-" + strconv.Itoa(i)
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		go func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			results <- w
		}()
	}
	for range refused {
		assertRefusal(t, <-results, 401, "BROKER_TOKEN_NOT_ACTIVE")
	}
	assertIdentity(t, requestCheck(t, h, good, ""), "cipher-actor:production")
	if f.lookups.Load() != refused+1 {
		t.Fatalf("Cipher lookups = %d, want %d", f.lookups.Load(), refused+1)
	}
}

func TestRefusedBindingDoesNotSpendTheProof(t *testing.T) {
	for _, name := range []string{"wrong_token_hash", "wrong_proof_key"} {
		t.Run(name, func(t *testing.T) {
			f := newCheckFixture(t)
			f.otherToken = "also-live-token"
			key, err := proof.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			f.otherThumbprint, err = proof.Thumbprint(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			h := f.service(t, []string{"https://relay.production.example"}).handler(false)
			good := f.prove(t, localTarget)
			bad := good
			if name == "wrong_token_hash" {
				bad.Token = f.otherToken
			} else {
				f.otherBinding.Store(true)
			}
			assertRefusal(t, requestCheck(t, h, bad, ""), 401, "invalid_proof")
			f.otherBinding.Store(false)
			assertIdentity(t, requestCheck(t, h, good, ""), "cipher-actor:production")
			assertRefusal(t, requestCheck(t, h, good, ""), 401, "proof_replayed")
		})
	}
}

func TestMalformedCipherAnswerIsNotAnInactiveCredential(t *testing.T) {
	f := newCheckFixture(t)
	f.rawAnswer = `{}`
	h := f.service(t, []string{"https://relay.production.example"}).handler(false)
	assertRefusal(t, requestCheck(t, h, f.prove(t, localTarget), ""), 503, "verification_unavailable")
}

func TestLocalCheckRejectsWrongCredentialShapes(t *testing.T) {
	for name, mutate := range map[string]func(*ciphertoken.Introspection){
		"launcher_only": func(a *ciphertoken.Introspection) {
			a.Session, a.ActorUID, a.Owner, a.BindingGeneration = "", "", "", 0
		},
		"unbound_session":         func(a *ciphertoken.Introspection) { a.ActorUID, a.Owner, a.BindingGeneration = "", "", 0 },
		"binding_without_key":     func(a *ciphertoken.Introspection) { a.Thumbprint = "" },
		"binding_without_session": func(a *ciphertoken.Introspection) { a.Session = "" },
		"held_person":             func(a *ciphertoken.Introspection) { a.Held = true },
		"wrong_client":            func(a *ciphertoken.Introspection) { a.ClientID = "launcher" },
		"wrong_scope":             func(a *ciphertoken.Introspection) { a.Scope = "read" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckFixture(t)
			mutate(&f.answer)
			h := f.service(t, []string{"https://relay.production.example"}).handler(false)
			assertRefusal(t, requestCheck(t, h, f.prove(t, localTarget), ""), 401, "not_an_actor_credential")
		})
	}
}

func TestLocalAndRemoteShareReplayStore(t *testing.T) {
	f := newCheckFixture(t)
	s := f.service(t, []string{remoteOrigin})
	s.remote = fixtureRemote([]string{remoteOrigin})
	in := f.prove(t, remoteTarget)
	assertIdentity(t, requestCheck(t, s.handler(false), in, ""), "cipher-actor:production")
	assertRefusal(t, requestCheck(t, s.handler(true), in, "Bearer "+peerToken), 401, "proof_replayed")
}

func TestRemoteCallerAndDirection(t *testing.T) {
	f := newCheckFixture(t)
	s := f.service(t, []string{remoteOrigin, "https://relay.production.example"})
	s.remote = fixtureRemote([]string{remoteOrigin})
	h := s.handler(true)
	assertRefusal(t, requestCheck(t, h, f.prove(t, remoteTarget), "Bearer "+actorToken), 401, "remote_caller_refused")
	s.delegates = map[string]peer{"https://relay.production.example": {}}
	assertRefusal(t, requestCheck(t, h, f.prove(t, localTarget), "Bearer "+peerToken), 403, "direction_not_allowed")
	if f.lookups.Load() != 0 {
		t.Fatal("unauthenticated or unlisted remote request reached Cipher")
	}
}

func TestConfiguredDelegationCarriesSeparateCredentialAndOriginalTarget(t *testing.T) {
	production := newCheckFixture(t)
	staging := newCheckFixture(t)
	staging.answer.Thumbprint = production.answer.Thumbprint
	stage := staging.service(t, []string{remoteOrigin})
	stage.mappingIssuer = "peer-supplied-label"
	stage.remote = fixtureRemote([]string{remoteOrigin})
	original := production.prove(t, remoteTarget)
	original.URL += "?omit-from-proof=1#fragment"
	remoteHandler := stage.handler(true)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got checkRequest
		if json.NewDecoder(r.Body).Decode(&got) != nil || got != original ||
			r.URL.Path != "/v1/check" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+peerToken || len(r.Header.Values("Authorization")) != 1 {
			t.Error("delegate changed the target, credential, proof, or HTTP envelope")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, _ := json.Marshal(got)
		r.Body = io.NopCloser(bytes.NewReader(body))
		remoteHandler.ServeHTTP(w, r)
	}))
	defer server.Close()
	s := production.service(t, []string{"https://relay.production.example"})
	s.http = noRedirects(server.Client())
	s.delegates = map[string]peer{remoteOrigin: {
		url: server.URL + "/v1/check", mappingIssuer: "cipher-actor:staging", account: fixedAccount(peerToken),
	}}
	assertIdentity(t, requestCheck(t, s.handler(false), original, ""), "cipher-actor:staging")
	if production.lookups.Load() != 0 || staging.lookups.Load() != 1 {
		t.Fatalf("Cipher lookups: production=%d staging=%d", production.lookups.Load(), staging.lookups.Load())
	}
}

func TestCheckPreservesEmptyPersonAndProjects(t *testing.T) {
	for _, path := range []string{"local", "delegated"} {
		t.Run(path, func(t *testing.T) {
			fixture := newCheckFixture(t)
			fixture.answer.Person = ""
			fixture.answer.Service = "system:serviceaccount:example:actor-workload"
			fixture.answer.Projects = nil
			s := fixture.service(t, []string{remoteOrigin})
			issuer := "cipher-actor:production"
			if path == "delegated" {
				s.remote = fixtureRemote([]string{remoteOrigin})
				server := httptest.NewTLSServer(s.handler(true))
				defer server.Close()
				s = newCheckFixture(t).service(t, []string{"https://relay.production.example"})
				s.http = noRedirects(server.Client())
				issuer = "cipher-actor:staging"
				s.delegates = map[string]peer{remoteOrigin: {
					url: server.URL + checkPath, mappingIssuer: issuer, account: fixedAccount(peerToken),
				}}
			}
			w := requestCheck(t, s.handler(false), fixture.prove(t, remoteTarget), "")
			var got struct {
				identity
				Person *string `json:"person"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
				got.Session != "pilot-session" || got.Owner != "theorem-session" || got.ActorUID != "actor-uid" ||
				got.BindingGeneration != 3 || got.MappingIssuer != issuer ||
				got.Person == nil || *got.Person != "" || got.Projects == nil || len(got.Projects) != 0 {
				t.Fatalf("check status = %d; want full identity with an empty person string and an empty projects array", w.Code)
			}
		})
	}
}

func TestDelegationRefusesRedirectWithoutSendingCredentials(t *testing.T) {
	f := newCheckFixture(t)
	var peerChecks, redirected atomic.Int32
	peerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case checkPath:
			peerChecks.Add(1)
			http.Redirect(w, r, "/unexpected", http.StatusSeeOther)
		case "/unexpected":
			redirected.Add(1)
		default:
			t.Errorf("unexpected peer path %q", r.URL.Path)
		}
	}))
	defer peerServer.Close()
	s, err := newService(config{Delegates: map[string]delegateConfig{
		remoteOrigin: {URL: peerServer.URL + checkPath, Audience: peerAudience, MappingIssuer: "cipher-actor:staging"},
	}}, nil, peerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	d := s.delegates[remoteOrigin]
	d.account = fixedAccount(peerToken)
	s.delegates[remoteOrigin] = d
	assertRefusal(t, requestCheck(t, s.handler(false), f.prove(t, remoteTarget), ""), 503, "verification_unavailable")
	if got := peerChecks.Load(); got != 1 {
		t.Fatalf("configured peer received %d checks, want 1", got)
	}
	if got := redirected.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests, want 0", got)
	}
}

type fixedAccount string

func (a fixedAccount) Read() (string, error) { return string(a), nil }

func fixtureRemote(origins []string) *remoteGate {
	allow := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		allow[origin] = struct{}{}
	}
	return &remoteGate{audience: peerAudience, callerEmail: peerEmail, origins: allow,
		verify: func(_ context.Context, token string) (oidc.Claims, error) {
			if token != peerToken {
				return oidc.Claims{}, oidc.ErrMalformed
			}
			return oidc.Claims{Issuer: oidc.GoogleIssuer, Subject: "123", Audience: []string{peerAudience}, Email: peerEmail, EmailVerified: true}, nil
		},
	}
}

type checkFixture struct {
	key             *ecdsa.PrivateKey
	answer          ciphertoken.Introspection
	lookups         atomic.Int32
	ended           atomic.Bool
	rawAnswer       string
	otherToken      string
	otherThumbprint string
	otherBinding    atomic.Bool
}

func newCheckFixture(t *testing.T) *checkFixture {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	validFor := int64(8)
	return &checkFixture{key: key, answer: ciphertoken.Introspection{
		Active: true, ClientID: ciphertoken.ExchangeClientID, Session: "pilot-session", Owner: "theorem-session",
		ActorUID: "actor-uid", BindingGeneration: 3, Person: "operator@example.com", Projects: []string{"INFRA"},
		ProjectScope: ciphertoken.ProjectScopeNamed, Thumbprint: jkt, ValidFor: &validFor,
	}}
}

func (f *checkFixture) service(t *testing.T, origins []string) *service {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lookups.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/oauth/introspect" || r.Header.Get("Authorization") != "Bearer "+accountToken ||
			r.ParseForm() != nil || len(r.PostForm["token"]) != 1 || r.PostForm.Get("token") == "" {
			t.Error("Cipher did not receive the actor token under the separate listener credential")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.rawAnswer != "" {
			_, _ = io.WriteString(w, f.rawAnswer)
			return
		}
		answer := f.answer
		token := r.PostForm.Get("token")
		if f.ended.Load() || (token != actorToken && token != f.otherToken) {
			answer = ciphertoken.Introspection{Active: false}
		} else if f.otherBinding.Load() {
			answer.Thumbprint = f.otherThumbprint
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(broker.Close)
	path := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(path, []byte(accountToken), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := newService(config{CipherURL: broker.URL, CipherAccountTokenFile: path,
		MappingIssuer: "cipher-actor:production", LocalOrigins: origins}, storage.NewMemoryStore(), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *checkFixture) prove(t *testing.T, target string) checkRequest {
	t.Helper()
	jwt, err := dpopproof.Sign(f.key, "POST", target, "", dpopproof.TokenHash(actorToken))
	if err != nil {
		t.Fatal(err)
	}
	return checkRequest{Token: actorToken, DPoP: jwt, Method: "POST", URL: target}
}

func requestCheck(t *testing.T, h http.Handler, in checkRequest, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/check", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		r.Header.Set("Authorization", bearer)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal("check response did not declare noncacheable JSON")
	}
	return w
}

func assertIdentity(t *testing.T, w *httptest.ResponseRecorder, issuer string) {
	t.Helper()
	var got identity
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Session != "pilot-session" || got.Owner != "theorem-session" ||
		got.ActorUID != "actor-uid" || got.BindingGeneration != 3 || got.Person != "operator@example.com" ||
		len(got.Projects) != 1 || got.Projects[0] != "INFRA" || got.MappingIssuer != issuer {
		t.Fatalf("check status = %d, did not return the complete expected identity", w.Code)
	}
}

func assertRefusal(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || strings.TrimSpace(w.Body.String()) != `{"code":"`+code+`"}` {
		t.Fatalf("check status = %d, want %d with only refusal code %q", w.Code, status, code)
	}
}
