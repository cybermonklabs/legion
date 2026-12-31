package cipherclient_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	internal "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type metadataAccount struct {
	email, assertion string
}

type metadataTrade struct {
	account, token string
}

// Not parallel: the metadata client reads GCE_METADATA_HOST from the process environment.
func TestMetadataPrincipalTracksAccount(t *testing.T) {
	const audience = "https://broker.example/metadata"
	issuer := oidctest.New(t)
	issuerKey := issuer.PublishKey(t, "metadata-key")
	account := func(email string) metadataAccount {
		return metadataAccount{email: email, assertion: issuer.Mint(t, issuerKey, map[string]any{
			"iss": issuer.URL(), "sub": email, "email": email, "email_verified": true, "aud": audience,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		})}
	}
	a := account("machine-a@example.iam.gserviceaccount.com")
	b := account("machine-b@example.iam.gserviceaccount.com")
	keyDir, key, keyPEM := writeKeyDir(t)
	if err := os.WriteFile(filepath.Join(keyDir, "enrollment"), []byte("fixture-enrollment\n"), 0600); err != nil {
		t.Fatal("write the original machine enrollment fixture")
	}
	thumbprint := keyThumbprint(t, key)
	for _, route := range []string{"machine", "person"} {
		t.Run(route, func(t *testing.T) {
			env := environment{
				"AGENT_SECRETS_MACHINE_IDENTITY": "metadata", "AGENT_SECRETS_MACHINE_AUDIENCE": audience,
				"AGENT_SECRETS_KEY_DIR": keyDir, "HOME": t.TempDir(), "AGENT_SECRETS_SIGNIN_DIR": t.TempDir(),
			}
			var person string
			if route == "person" {
				person = configureMetadataActorSignIn(t, env, keyPEM, thumbprint)
			}
			for _, scenario := range []string{"disk", "memory", "email unavailable", "account changes during exchange"} {
				t.Run(scenario, func(t *testing.T) {
					var answer atomic.Pointer[metadataAccount]
					answer.Store(&a)
					host, identityReads := serveChangingMetadata(t, &answer, audience)
					t.Setenv("GCE_METADATA_HOST", host)
					broker, trades := serveMetadataBroker(t, person, a, b)
					o := newOrigin(t)
					env := env.with("GCE_METADATA_HOST", host).with("AGENT_SECRETS_URL", broker).with("XDG_RUNTIME_DIR", cacheRigRuntimeDir(t))
					var inactive string
					base := ownTransport(t)
					cfg := cipherclient.SessionCredentialConfig{Getenv: env.getenv, Origin: o.server.URL, Session: "fixture-metadata-session"}
					newTransport := func() http.RoundTripper {
						credential, err := cipherclient.NewSessionCredential(cfg)
						if err != nil {
							t.Fatal("construct public metadata session credential")
						}
						return credential.Transport(cacheRigTransport(func(r *http.Request) (*http.Response, error) {
							if inactive != "" && r.Header.Get("Authorization") == "DPoP "+inactive {
								return cacheRigInactive(), nil
							}
							return base.RoundTrip(r)
						}))
					}
					first := newTransport()
					send := func(transport http.RoundTripper) string {
						if _, err := cacheRigRequest(t, transport, o.server.URL); err != nil {
							t.Fatal("public metadata credential could not reach the origin")
						}
						return metadataOriginToken(t, o, thumbprint)
					}
					initial := send(first)
					if got := trades(); len(got) != 1 || got[0].account != a.email || got[0].token != initial {
						t.Fatal("the initial request did not present the token the broker issued for account A")
					}
					request := first
					if scenario == "disk" {
						request = newTransport()
					}
					if before := identityReads.Load(); send(request) != initial || len(trades()) != 1 || identityReads.Load() != before {
						t.Fatal("an unchanged account did not reuse its broker token without fetching another assertion")
					}
					if scenario == "email unavailable" || scenario == "account changes during exchange" {
						request = newTransport()
						if scenario == "email unavailable" {
							answer.Store(&metadataAccount{assertion: a.assertion})
						} else {
							answer.Store(&metadataAccount{email: b.email, assertion: a.assertion})
						}
						if _, err := cacheRigRequest(t, request, o.server.URL); err == nil {
							t.Error("unconfirmed metadata account reached the origin without an error")
						}
						if reached := len(o.taken()); reached != 0 || len(trades()) != 1 {
							t.Errorf("unconfirmed metadata account made %d origin requests and %d new exchanges, want zero of each", reached, len(trades())-1)
						}
					}
					answer.Store(&b)
					var presented string
					switch scenario {
					case "memory":
						if send(request) != initial || len(trades()) != 1 {
							t.Error("the same credential did not reuse the fresh token after the metadata account changed")
						}
						child := runCommand(t, buildSessionRequest(t), env, "-session", cfg.Session, o.server.URL+originPath)
						child.checkHTTPResult(t, http.StatusOK, 0)
						presented = metadataOriginToken(t, o, thumbprint)
					case "disk":
						presented = send(newTransport())
					default:
						presented = send(request)
					}
					if presented == initial {
						t.Error("after the default account changed to B, the origin received account A's token")
					}
					got := trades()
					if len(got) != 2 {
						t.Errorf("after switching accounts, the broker got %d trades total, want two", len(got))
					} else if got[1].account != b.email || got[1].token != presented {
						t.Error("the second trade did not prove account B and issue the token the origin received")
					}
					if scenario == "memory" {
						inactive = initial
						if send(first) != presented || len(trades()) != 2 {
							t.Error("the original credential did not refill with the current account's cached token")
						}
					}
				})
			}
		})
	}
}

// Not parallel: the fallback control sets the process metadata host.
func TestMetadataCredentialUsesTheConfiguredHost(t *testing.T) {
	const audience = "https://broker.example/metadata"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "metadata-key")
	account := func(email string) metadataAccount {
		return metadataAccount{email: email, assertion: issuer.Mint(t, key, map[string]any{
			"iss": issuer.URL(), "sub": email, "email": email, "email_verified": true, "aud": audience,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		})}
	}
	a := account("machine-a@example.iam.gserviceaccount.com")
	b := account("machine-b@example.iam.gserviceaccount.com")
	var process, configured atomic.Pointer[metadataAccount]
	process.Store(&a)
	configured.Store(&b)
	processHost, processReads := serveChangingMetadata(t, &process, audience)
	configuredHost, configuredReads := serveChangingMetadata(t, &configured, audience)
	t.Setenv("GCE_METADATA_HOST", processHost)
	broker, trades := serveMetadataBroker(t, "", a, b)
	o := newOrigin(t)
	env := environment{
		"AGENT_SECRETS_URL": broker, "AGENT_SECRETS_MACHINE_IDENTITY": "metadata",
		"AGENT_SECRETS_MACHINE_AUDIENCE": audience, "GCE_METADATA_HOST": configuredHost,
		"HOME": t.TempDir(), "AGENT_SECRETS_SIGNIN_DIR": t.TempDir(),
	}
	if err := o.get(t, env, "fixture-metadata-session"); err != nil {
		t.Fatal("public metadata credential could not reach the origin")
	}
	got, seen := trades(), o.taken()
	if len(got) != 1 || len(seen) != 1 || got[0].account != b.email || seen[0].authorization != "DPoP "+got[0].token {
		t.Error("the origin did not receive the token issued for the configured metadata account")
	}
	if processReads.Load() != 0 || configuredReads.Load() != 1 {
		t.Errorf("process and configured metadata hosts got %d and %d assertion reads, want zero and one",
			processReads.Load(), configuredReads.Load())
	}
}

func serveChangingMetadata(t *testing.T, answer *atomic.Pointer[metadataAccount], audience string) (string, *atomic.Int64) {
	t.Helper()
	var identityReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "invalid metadata request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		current := answer.Load()
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			if current.email == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, current.email+"\n")
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			if r.URL.Query().Get("audience") != audience || r.URL.Query().Get("format") != "full" {
				http.Error(w, "invalid identity request", http.StatusBadRequest)
				return
			}
			identityReads.Add(1)
			_, _ = io.WriteString(w, current.assertion)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://"), &identityReads
}

func serveMetadataBroker(t *testing.T, person string, accounts ...metadataAccount) (string, func() []metadataTrade) {
	t.Helper()
	var mu sync.Mutex
	var trades []metadataTrade
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth/token" || r.Method != http.MethodPost || r.ParseForm() != nil {
			http.Error(w, "invalid trade request", http.StatusBadRequest)
			return
		}
		assertion := r.PostForm.Get("subject_token")
		if person == "" {
			if r.PostForm.Get("subject_token_type") != oauthwire.SubjectTokenTypeGoogle || r.PostForm.Has("actor_token") {
				http.Error(w, "invalid machine trade", http.StatusBadRequest)
				return
			}
		} else {
			subject, err := internal.PersonOf(assertion)
			if err != nil || subject != person || r.PostForm.Get("subject_token_type") != oauthwire.SubjectTokenTypePerson ||
				r.PostForm.Get("actor_token_type") != oauthwire.ActorTokenTypeMachine {
				http.Error(w, "invalid person trade", http.StatusBadRequest)
				return
			}
			assertion = r.PostForm.Get("actor_token")
		}
		for _, account := range accounts {
			if assertion != account.assertion {
				continue
			}
			token := uuid.NewString()
			mu.Lock()
			trades = append(trades, metadataTrade{account: account.email, token: token})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
			return
		}
		http.Error(w, "unknown metadata assertion", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []metadataTrade {
		mu.Lock()
		defer mu.Unlock()
		return append([]metadataTrade(nil), trades...)
	}
}

func configureMetadataActorSignIn(t *testing.T, env environment, keyPEM, thumbprint string) string {
	t.Helper()
	const person, clientID, secret = "fixture-person@example.com", "fixture-client", "fixture-client-secret"
	issuer := oidctest.New(t)
	issuer.EnableDeviceFlow(issuer.PublishKey(t, "sign-in-key"), clientID, secret)
	issuer.SignInByDefault(map[string]any{"sub": person, "email": person, "email_verified": true})
	flow := internal.DeviceFlow{Issuer: issuer.URL(), ClientID: clientID, ClientSecret: secret, HTTP: &http.Client{Transport: ownTransport(t)}}
	ctx := testwait.Context(t)
	authorization, err := flow.Start(ctx)
	if err != nil || issuer.ApproveDeviceCode(authorization.UserCode) != nil {
		t.Fatal("approve fixture sign-in")
	}
	signIn, err := flow.Wait(ctx, authorization)
	if err != nil {
		t.Fatal("finish fixture sign-in")
	}
	store := internal.SignInStore{Dir: env["AGENT_SECRETS_SIGNIN_DIR"]}
	if err := store.Write(internal.SignInRecord{
		Person: person, Issuer: issuer.URL(), ClientID: clientID, RefreshToken: signIn.RefreshToken,
		BoxKey: keyPEM, Thumbprint: thumbprint, SignedInAt: time.Now(),
	}); err != nil {
		t.Fatal("write fixture sign-in record")
	}
	env["AGENT_SECRETS_SIGNIN_ISSUER"] = issuer.URL()
	env["AGENT_SECRETS_SIGNIN_CLIENT_ID"] = clientID
	env["AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE"] = writeSecretFile(t, "signin-client", secret)
	return person
}

func metadataOriginToken(t *testing.T, o *origin, thumbprint string) string {
	t.Helper()
	seen := o.taken()
	if len(seen) != 1 {
		t.Fatalf("the origin saw %d requests, want one", len(seen))
	}
	token, ok := strings.CutPrefix(seen[0].authorization, "DPoP ")
	if !ok || token == "" {
		t.Fatal("the origin did not receive a DPoP access token")
	}
	claims, jkt := verifiedProof(t, seen[0].proof)
	if claims.ATH != tokenHash(token) || jkt != thumbprint {
		t.Error("the origin's proof did not bind the token to the fixture's key")
	}
	return token
}
