// packages/envoy/internal/cipher/helper/passthrough_signin_test.go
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

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// signedInPerson is the person signedInBox signs in on the box.
const signedInPerson = "ada@example.com"

// boxMachine is this machine's own identity, the actor token of a person's trade on it.
type boxMachine struct{}

func (boxMachine) Token(context.Context) (string, string, error) {
	return "this-machine's-identity-token", oauthwire.SubjectTokenTypeGoogle, nil
}

func (boxMachine) Describe() string { return "this machine" }

// signedInBox is the sign-in `agent-secrets login` leaves on a box: signedInPerson's device
// grant at an issuer, kept with a box key of its own, read through the REAL
// cipherclient.SignInAuthority that agent-secrets-helper serves its sessions with
// (cmd/cipher-helper, signInAuthority). Its trades go to tokenURL.
func signedInBox(t *testing.T, tokenURL string) *cipherclient.SignInAuthority {
	t.Helper()
	const clientID = "example-device-client"
	deviceClientWord := clientID + "-word" // the device client's shared word, which the stand-in issuer checks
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
	// The code is already approved, so the fixture redeems it with one token request rather than
	// DeviceFlow.Wait, which waits the code's poll interval before its first poll.
	// Config.Exchange sends the device poll's form, with the empty `code` field Exchange always
	// adds (which the stand-in issuer's device grant does not read), through the round trip and
	// decoder Config.DeviceAccessToken uses (x/oauth2's retrieveToken), so every answer Wait's
	// poll refuses is refused here, and the checks after it are DeviceFlow.signIn's. Its deadline is
	// the one Wait gives its poll: the end of the bounded code (cipherclient.BoundDeviceAuth).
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
	// One request, its client's secret in the form, as DeviceFlow's config sends it
	// (oauth2.AuthStyleInParams).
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
	// No timeout of the fixture's own: the row holds the trade at its gate for as long as it
	// needs, and a client timeout would end that hold, and the row, on a slow host.
	return &cipherclient.SignInAuthority{
		Store: store, Machine: boxMachine{}, Flow: flow, BrokerURL: cipheraddr.New(tokenURL), HTTP: &http.Client{},
	}
}

// TestAPassThroughOpAnswersInsideItsBoundWhileTheBoxsSignInIsTrading: A10 says the helper
// answers every request it accepted within the time its client waits, and adds that no lock the
// helper holds for its own work outlives a caller's bound.
//
// A box a person has signed in on enrols every call under that person's authority
// (Broker.signingAuthority), and cipherclient.SignInAuthority.Current holds its lock across the
// trade that renews that authority. A registered session's enrollLoop makes that trade on the
// serve loop's context, which has no deadline. An enroll-session-key that arrives while the trade
// is in flight waits for the lock only while its own context lives (ctxlock), so the wait ends at
// the bound (Server.brokerCall) before the op has sent the broker anything, and the op answers
// what it knows: ENROLL_FAILED, timed out waiting for the person's sign-in. The row asserts that
// code and that text, which brokerCall's timer (ENROLL_OUTCOME_UNKNOWN) never gives, and that the
// fake received no enroll while the op waited. That count shows the failure is known, since the
// broker made nothing, and that the wait that ended was Current's and not Refused's, whose error
// carries the same text after a refused enroll.
//
// The trade waits at a gate the row opens once it has read its answer, so the trade lasts as long
// as the row needs and no longer. The bound and brokerCall's timer run on the server's fake clock
// (newRigOn): the row moves it to the bound and never to the timer, so the answer can be no one's
// but the op's.
//
// The named revert: put a sync.Mutex back as SignInAuthority.mu, as it was before ctxlock. The
// op then waits out the trade with no context and never answers while the trade is held, and the
// row fails at the shared wait's bound on its reply; under the real clock brokerCall's timer would
// answer it ENROLL_OUTCOME_UNKNOWN at the bound plus 1 s, as
// TestAnOpHeldOnALockAnswersUnknownAtTheBoundAndSendsNothingAfter reads, though the broker made
// nothing.
func TestAPassThroughOpAnswersInsideItsBoundWhileTheBoxsSignInIsTrading(t *testing.T) {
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
	// Registered after the rig and the token server, so the trade is let go before their Close.
	t.Cleanup(releaseTrade)

	// A session the helper registered for itself enrols, as enrollLoop does, and its trade for
	// the person's token is the one held.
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

	const what = "enroll-session-key while the box's sign-in is trading"
	replies := sendCall(t, r.sock, Request{Op: "enroll-session-key", RuntimeID: "rt-during-the-trade", Thumbprint: "tp-during-the-trade"})
	armBrokerCall(t, r.clock, replies, what)
	r.clock.Advance(DefaultBrokerCallBound)
	resp := replyOf(t, replies, what)
	// Read before the trade is let go: the registered session's own enroll follows its trade.
	r.fake.mu.Lock()
	arrivals := r.fake.enrollArrivals
	r.fake.mu.Unlock()
	// Each is checked apart, so a failing row reports every one that is wrong.
	if resp.OK || resp.Code != CodeEnrollFailed {
		t.Errorf("%s: %+v; want %s, a known failure: the op sent the broker nothing", what, resp, CodeEnrollFailed)
	}
	if want := "timed out waiting for " + signedInPerson + "'s sign-in on this machine"; !strings.Contains(resp.Error, want) {
		t.Errorf("%s: error %q; want it to name the sign-in it waited on: %q", what, resp.Error, want)
	}
	if arrivals != 0 {
		t.Errorf("the fake received %d POST /v1/enrollments while enroll-session-key waited for the sign-in; want none", arrivals)
	}

	// The trade the op stood behind goes on to its own answer, and the registered session enrols
	// under the person's credential.
	releaseTrade()
	if err := testwait.Receive(t, "the registered session's enrollment to end once its trade was let go", registered); err != nil {
		t.Fatalf("the registered session's enrollment, once its trade ended: %v", err)
	}
}
