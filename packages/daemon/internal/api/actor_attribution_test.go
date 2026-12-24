package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"google.golang.org/api/idtoken"
	"google.golang.org/api/option"
)

func TestActorAttribution(t *testing.T) {
	const (
		audience = "https://project-daemon.example.test"
		gateway  = "gateway@production.iam.gserviceaccount.com"
		relay    = "relay@production.iam.gserviceaccount.com"
	)
	issue := "TEST-123"
	for _, tc := range []struct {
		name, issuer, caller, tokenAudience, body string
		lookup                                    ActorAttributionRecord
		wait                                      time.Duration
		err                                       error
		status                                    int
		priority                                  string
	}{
		{name: "ungranted principal", caller: "gateway@staging.iam.gserviceaccount.com", status: 403},
		{name: "principal prefix is no grant", caller: gateway + ".example.test", status: 403},
		{name: "no bearer", status: 401},
		{name: "invalid signature", caller: gateway, tokenAudience: "invalid-token", status: 401},
		{name: "wrong audience", caller: gateway, tokenAudience: audience + "/other", status: 401},
		{name: "wrong issuer", caller: gateway, issuer: "https://issuer.example.test", status: 401},
		{name: "unverified email", caller: gateway, issuer: "unverified-email", status: 401},
		{name: "spoofed role", caller: gateway, body: `{"actor_uid":"uid","role":"controller"}`, status: 400},
		{name: "wrong field name", caller: gateway, body: `{"ACTOR_UID":"uid"}`, status: 400},
		{name: "duplicate UID", caller: gateway, body: `{"actor_uid":"uid","actor_uid":"other"}`, status: 400},
		{name: "empty UID", caller: gateway, body: `{"actor_uid":""}`, status: 400},
		{name: "trailing JSON", caller: gateway, body: `{"actor_uid":"uid"} {}`, status: 400},
		{name: "not found", caller: gateway, status: 404},
		{name: "lookup unavailable", caller: gateway, err: errors.New("store unavailable"), status: 503},
		{name: "late answer", caller: gateway, lookup: ActorAttributionRecord{Issue: issue, High: true}, wait: 5*time.Second + time.Nanosecond, status: 503},
		{name: "effective P0", caller: gateway, lookup: ActorAttributionRecord{Issue: issue, High: true}, status: 200, priority: "high"},
		{name: "ordinary issue", caller: relay, lookup: ActorAttributionRecord{Issue: issue}, status: 200, priority: "normal"},
		{name: "controller", caller: relay, lookup: ActorAttributionRecord{Controller: true}, status: 200, priority: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(1_700_000_000, 123_456_789).UTC()
			now := start
			looks := 0
			handler := newActorAttribution(ActorAttributionOptions{
				Project: "test", Audience: audience, GatewayPrincipal: gateway, RelayPrincipal: relay,
				Lookup: func(_ context.Context, uid string) (ActorAttributionRecord, error) {
					looks++
					if uid != "uid" {
						t.Fatalf("lookup UID = %q", uid)
					}
					now = now.Add(tc.wait)
					return tc.lookup, tc.err
				},
			}, func(_ context.Context, token, want string) (*idtoken.Payload, error) {
				if want != audience || token != "test-token" {
					t.Fatalf("token or audience passed to validator incorrectly: %q, %q", token, want)
				}
				if tc.tokenAudience != "" && tc.tokenAudience != want {
					return nil, errors.New("invalid Google token")
				}
				issuer := tc.issuer
				if issuer == "" || issuer == "unverified-email" {
					issuer = "https://accounts.google.com"
				}
				return &idtoken.Payload{Issuer: issuer, Claims: map[string]any{"email": tc.caller, "email_verified": tc.issuer != "unverified-email"}}, nil
			}, func() time.Time { return now })
			body := tc.body
			if body == "" {
				body = `{"actor_uid":"uid"}`
			}
			req := httptest.NewRequest(http.MethodPost, "https://project-daemon.example.test/v1/actor-attribution", strings.NewReader(body))
			if tc.caller != "" {
				req.Header.Set("Authorization", "Bearer test-token")
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 400 || tc.status == 401 || tc.status == 403 {
				if looks != 0 {
					t.Fatalf("refused request read %d owner records", looks)
				}
				return
			}
			if looks != 1 {
				t.Fatalf("owner lookups = %d, want 1", looks)
			}
			if tc.status != 200 {
				return
			}
			var got struct {
				Project    string          `json:"project"`
				Issue      json.RawMessage `json:"issue"`
				Priority   string          `json:"priority"`
				ObservedAt time.Time       `json:"observed_at"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			wantIssue := `"TEST-123"`
			if tc.lookup.Controller {
				wantIssue = "null"
			}
			if got.Project != "test" || string(got.Issue) != wantIssue || got.Priority != tc.priority || !got.ObservedAt.Equal(start) {
				t.Fatalf("unexpected attribution: %s", w.Body.String())
			}
		})
	}
}

func TestActorAttributionIsOnlyRegisteredWhenConfigured(t *testing.T) {
	for _, tc := range []struct {
		name, scheme string
		enabled      bool
		status       int
	}{
		{"disabled", "https", false, http.StatusNotFound},
		{"plaintext", "http", true, http.StatusNotFound},
		{"TLS", "https", true, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{}
			if tc.enabled {
				opts.ActorAttribution = NewActorAttribution(ActorAttributionOptions{
					Project: "test", Audience: "https://project-daemon.example.test",
					GatewayPrincipal: "gateway@production.iam.gserviceaccount.com",
					RelayPrincipal:   "relay@production.iam.gserviceaccount.com",
					Lookup: func(context.Context, string) (ActorAttributionRecord, error) {
						t.Fatal("missing credentials must never reach the owner lookup")
						return ActorAttributionRecord{}, nil
					},
				})
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.scheme+"://project-daemon.example.test/v1/actor-attribution", nil)
			NewServer("127.0.0.1", 0, opts).Handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
		})
	}
}

func TestActorAttributionValidatesGoogleToken(t *testing.T) {
	const audience = "https://project-daemon.example.test"
	const gateway = "gateway@production.iam.gserviceaccount.com"
	const relay = "relay@production.iam.gserviceaccount.com"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwk := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "test", Algorithm: "RS256", Use: "sig"}
	keys, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk}})
	if err != nil {
		t.Fatal(err)
	}
	validator, err := idtoken.NewValidator(t.Context(), option.WithHTTPClient(&http.Client{
		Transport: actorAttributionRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://www.googleapis.com/oauth2/v3/certs" {
				t.Fatalf("unexpected key request: %s", r.URL)
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(keys)))}, nil
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), jwk.KeyID))
	if err != nil {
		t.Fatal(err)
	}
	handler := newActorAttribution(ActorAttributionOptions{
		Project: "TEST", Audience: audience, GatewayPrincipal: gateway, RelayPrincipal: relay,
		Lookup: func(_ context.Context, uid string) (ActorAttributionRecord, error) {
			if uid != "test-actor" {
				t.Fatalf("unexpected UID %q", uid)
			}
			return ActorAttributionRecord{Issue: "TEST-123", High: true}, nil
		},
	}, validator.Validate, time.Now)
	for _, row := range []struct {
		name, email, aud string
		lifetime         time.Duration
		code             int
	}{
		{"gateway", gateway, audience, time.Minute, 200},
		{"relay", relay, audience, time.Minute, 200},
		{"other environment", "gateway@staging.iam.gserviceaccount.com", audience, time.Minute, 403},
		{"other daemon", gateway, audience + "/other", time.Minute, 401},
		{"expired", gateway, audience, -time.Minute, 401},
	} {
		t.Run(row.name, func(t *testing.T) {
			token, err := jwt.Signed(signer).Claims(map[string]any{
				"iss": "https://accounts.google.com", "aud": row.aud, "sub": "1234",
				"exp": time.Now().Add(row.lifetime).Unix(), "email": row.email, "email_verified": true,
			}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, audience+"/v1/actor-attribution", strings.NewReader(`{"actor_uid":"test-actor"}`))
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != row.code {
				t.Fatalf("status = %d, want %d (%s)", w.Code, row.code, w.Body.String())
			}
		})
	}
}

type actorAttributionRoundTrip func(*http.Request) (*http.Response, error)

func (f actorAttributionRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
