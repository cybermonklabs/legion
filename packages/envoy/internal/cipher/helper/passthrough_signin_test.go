//go:build linux

package helper

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testwait"
)

const signedInPerson = "ada@example.com"

type boxMachine struct{}

func (boxMachine) Token(context.Context) (string, string, error) {
	return "this-machine's-identity-token", oauthwire.SubjectTokenTypeGoogle, nil
}

func (boxMachine) Describe() string { return "this machine" }

func signedInBox(t *testing.T, tokenURL string) *cipherclient.SignInAuthority {
	t.Helper()
	const clientID = "example-device-client"
	deviceClientWord := clientID + "-word"
	issuer := oidctest.New(t)
	issuer.EnableDeviceFlow(issuer.PublishKey(t, "google-key"), clientID, deviceClientWord)
	issuer.SignInByDefault(map[string]any{"sub": signedInPerson, "email": signedInPerson, "email_verified": true})
	flow := &cipherclient.DeviceFlow{Issuer: issuer.URL(), ClientID: clientID, ClientSecret: deviceClientWord}
	setupCtx := testwait.Context(t)
	authorization, err := flow.Start(setupCtx)
	if err != nil {
		t.Fatalf("start the sign-in: %v", err)
	}
	if err := issuer.ApproveDeviceCode(authorization.UserCode); err != nil {
		t.Fatalf("type the code in: %v", err)
	}
	req, err := http.NewRequestWithContext(setupCtx, http.MethodGet, issuer.URL()+"/.well-known/openid-configuration", nil)
	if err != nil {
		t.Fatalf("make the issuer discovery request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("read the issuer discovery document: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("read the issuer discovery document: HTTP %d", resp.StatusCode)
	}
	var discovery struct {
		TokenURL string `json:"token_endpoint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&discovery); err != nil {
		t.Fatalf("decode the issuer discovery document: %v", err)
	}
	if discovery.TokenURL == "" {
		t.Fatal("the issuer discovery document names no token_endpoint")
	}
	config := oauth2.Config{
		ClientID:     clientID,
		ClientSecret: deviceClientWord,
		Endpoint:     oauth2.Endpoint{TokenURL: discovery.TokenURL, AuthStyle: oauth2.AuthStyleInParams},
		Scopes:       cipherclient.SignInScopes,
	}
	bounded := *authorization
	cipherclient.BoundDeviceAuth(&bounded, time.Now())
	ctx, cancel := context.WithDeadline(setupCtx, bounded.Expiry)
	defer cancel()
	token, err := config.Exchange(ctx, "",
		oauth2.SetAuthURLParam("grant_type", "urn:ietf:params:oauth:grant-type:device_code"),
		oauth2.SetAuthURLParam("device_code", authorization.DeviceCode),
		oauth2.SetAuthURLParam("scope", strings.Join(config.Scopes, " ")),
	)
	if err != nil {
		t.Fatalf("redeem the approved device code: %v", redact.Class(err))
	}
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		t.Fatal("the device token response lacked a non-empty id_token")
	}
	if token.RefreshToken == "" {
		t.Fatal("the device token response lacked a refresh_token")
	}
	if person, err := cipherclient.PersonOf(idToken); err != nil || person != signedInPerson {
		t.Fatalf("the device token response lacked an id_token for %s", signedInPerson)
	}
	if got := issuer.TokenRequests(); !slices.Equal(got, []string{"client_secret_post"}) {
		t.Fatalf("the issuer received the token requests %q, want one, authenticated client_secret_post", got)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	store := cipherclient.SignInStore{Dir: filepath.Join(t.TempDir(), "signins")}
	if err := store.Write(cipherclient.SignInRecord{
		Person: signedInPerson, Issuer: flow.Issuer, ClientID: clientID, RefreshToken: token.RefreshToken,
		BoxKey:     string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		Thumbprint: "thumbprint-of-" + signedInPerson, SignedInAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("keep the sign-in: %v", err)
	}
	return &cipherclient.SignInAuthority{
		Store: store, Machine: boxMachine{}, Flow: flow, BrokerURL: cipheraddr.New(tokenURL), HTTP: &http.Client{},
	}
}

func TestAnEnrollmentAnswersInsideItsBoundWhileTheBoxsSignInIsTrading(t *testing.T) {
	t.Parallel()
	var trades atomic.Int64
	tradeStarted := make(chan struct{})
	tradeGate := make(chan struct{})
	releaseTrade := sync.OnceFunc(func() { close(tradeGate) })
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != cipherclient.TokenPath {
			http.NotFound(w, r)
			return
		}
		if trades.Add(1) == 1 {
			close(tradeStarted)
			select {
			case <-tradeGate:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("access-token-%d", trades.Load()), "token_type": "DPoP", "expires_in": 3600,
			"credential_id": "credential-1", "credential_expires_at": "2099-01-01T00:00:00Z",
		})
	}))
	t.Cleanup(tokens.Close)

	r := newRigOn(t, "")
	r.login(t)
	r.srv.Broker.SignIns = signedInBox(t, tokens.URL)
	t.Cleanup(releaseTrade)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	registered := make(chan error, 1)
	go func() {
		_, _, err := r.srv.Broker.EnrollIdentity(context.Background(), identity{
			RuntimeID: "session-registered-on-this-box", Thumbprint: "tp-registered", Key: key,
		})
		registered <- err
	}()
	testwait.Receive(t, "the registered session's enrollment to trade for the person's token", tradeStarted)

	const what = "an enrollment while the box's sign-in is trading"
	waiting := make(chan error, 1)
	go func() {
		ctx, cancel := r.clock.WithTimeout(context.Background(), DefaultBrokerCallBound)
		defer cancel()
		_, _, err := r.srv.Broker.EnrollIdentity(ctx, identity{RuntimeID: "rt-during-the-trade", Thumbprint: "tp-during-the-trade"})
		waiting <- err
	}()
	fireArmedAt(t, r.clock, r.clock.Now().Add(DefaultBrokerCallBound), what+": its bound")
	failure := testwait.Receive(t, what, waiting)
	r.fake.mu.Lock()
	arrivals := r.fake.enrollArrivals
	r.fake.mu.Unlock()
	if failure == nil || outcomeUnknown(failure) {
		t.Errorf("%s: %v; want a known failure: the op sent the broker nothing", what, failure)
	}
	if want := "timed out waiting for " + signedInPerson + "'s sign-in on this machine"; failure == nil || !strings.Contains(failure.Error(), want) {
		t.Errorf("%s: error %v; want it to name the sign-in it waited on: %q", what, failure, want)
	}
	if arrivals != 0 {
		t.Errorf("the fake received %d POST /v1/enrollments while the enrollment waited for the sign-in; want none", arrivals)
	}

	releaseTrade()
	if err := testwait.Receive(t, "the registered session's enrollment to end once its trade was let go", registered); err != nil {
		t.Fatalf("the registered session's enrollment, once its trade ended: %v", err)
	}
}
