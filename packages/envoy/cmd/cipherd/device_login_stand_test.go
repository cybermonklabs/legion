//go:build unix

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

//nolint:paralleltest // it sets the transport of every client internal/cipherclient makes in the process (cipherclient.SetTransport).
func TestTheGoClientTradesADeviceLoginAndSendsOnceUntilTheLoginIsRevoked(t *testing.T) {
	t.Cleanup(func() {
		if t.Skipped() {
			t.Error("the stand skipped, so a binary or an input it needs is missing; the stand fails instead of skipping")
		}
	})
	step := func(format string, args ...any) {
		t.Helper()
		t.Logf("%s %s", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
	}
	ctx := testwait.Context(t)

	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	google.PublishKey(t, "google-key")
	broker := startBroker(t, brokerOptions{Env: googleExchangeEnv(t, storetest.URL(t), cluster, github, google, longAccessSeconds)})
	broker.AwaitRecord(t, "google person sign-in", map[string]any{"issuer": google.URL(), "audience": deviceAudience})
	requireHealthy(t, broker.Addr)
	brokerURL := "http://" + broker.Addr
	step("cipherd serves with person sign-in on")

	traffic := &standTraffic{base: brokerTransport, broker: broker.Addr}
	cipherclient.SetTransport(traffic)
	t.Cleanup(func() { cipherclient.SetTransport(nil) })

	ui := ciphertest.NewClient(t, brokerURL, broker.Addr)
	ui.DPoP = cipherclient.NewDPoPTransport
	ui.UIToken = accountToken(t, cluster, clusterKey, apiAccount)
	logins := &standLogins{ui: ui, revoked: map[string]bool{}}
	t.Cleanup(func() {
		for _, credentialID := range logins.approved {
			if logins.revoked[credentialID] {
				continue
			}
			if status, state := logins.revoke(t, credentialID); status != http.StatusOK || state != "revoked" {
				t.Errorf("the cleanup's revoke of a login the test approved answered HTTP %d state %q, want 200 revoked", status, state)
				continue
			}
			step("the cleanup revoked a login the test left approved")
		}
	})

	accountFile := filepath.Join(t.TempDir(), "listener-account")
	if err := os.WriteFile(accountFile, []byte(accountToken(t, cluster, clusterKey, listenerAccount)+"\n"), 0o600); err != nil {
		t.Fatal("could not write the listener's account token file")
	}
	const registrationBearer = "device-login-stand-registration"
	natsURL := testnats.URL(t)
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: natsURL, MachineID: "device-login-stand", Token: registrationBearer, PublicURL: true,
		Env: []string{"ENVOY_AGENT_SECRETS_URL=" + brokerURL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountFile},
	})
	testwait.Until(t, "the listener to report healthy", func() (int, bool) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, listener.URL+"/healthz", nil)
		if err != nil {
			t.Fatal("could not make the listener's health request")
		}
		response, err := brokerHTTP.Do(request)
		if err != nil {
			return 0, false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		healthy := json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
		return response.StatusCode, response.StatusCode == http.StatusOK && healthy
	})

	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal("could not open JetStream on the listener's NATS server")
	}
	target := uuid.NewString()
	subject := contracts.LegacyAgentSubject(target)
	recipient := listenertest.StartStandIn(t, conn, target, listenertest.Done)
	registration, err := json.Marshal(map[string]any{
		"session_id": target, "self_subscribed": true, "topics": []string{}, "title": "device login stand recipient", "dir": "/test/device-login-stand",
		"delivery": map[string]any{"consumer": true, "epoch": "device-login-stand"},
	})
	if err != nil {
		t.Fatal("could not encode the recipient's registration")
	}
	register, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.URL+"/v1/interests/subscribe", bytes.NewReader(registration))
	if err != nil {
		t.Fatal("could not make the recipient's registration request")
	}
	register.Header.Set("Authorization", "Bearer "+registrationBearer)
	register.Header.Set("Content-Type", "application/json")
	registered, err := brokerHTTP.Do(register)
	if err != nil {
		t.Fatal("the listener did not answer the recipient's registration")
	}
	registered.Body.Close()
	if registered.StatusCode != http.StatusOK {
		t.Fatalf("the recipient's registration answered HTTP %d, want 200", registered.StatusCode)
	}
	stored := func() uint64 {
		info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(ctx))
		if err != nil {
			t.Fatalf("UNKNOWN: the listener's stream %s could not be read", bus.Stream)
		}
		return info.State.Subjects[subject]
	}
	taken, delivered := 0, map[string]int{}
	deliveredEvents := func() map[string]int {
		for ; taken < recipient.Frames(); taken++ {
			var envelope listenerwire.Envelope
			if json.Unmarshal(recipient.Next(t).Msg.Data, &envelope) != nil {
				t.Fatal("UNKNOWN: a frame the recipient took holds no envelope")
			}
			delivered[envelope.EventID]++
		}
		return delivered
	}
	if stored() != 0 || recipient.Frames() != 0 {
		t.Fatal("the recipient's subject held a message before the first send")
	}
	step("the listener serves and the recipient is registered")

	send := func(home string) (int, string, error) {
		env := map[string]string{"HOME": home, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login", "AGENT_SECRETS_URL": brokerURL}
		credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
			Origin: listener.URL, Getenv: func(name string) string { return env[name] },
		})
		if err != nil {
			return 0, "", err
		}
		payload, err := json.Marshal(listenerwire.SendRequest{
			MessageBody:   listenerwire.MessageBody{Source: "agent", Message: "device login stand message", IdempotencyKey: uuid.NewString()},
			TargetSession: target,
		})
		if err != nil {
			t.Fatal("could not encode the stand's message")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.URL+"/v1/messages/send", bytes.NewReader(payload))
		if err != nil {
			t.Fatal("could not make the stand's send request")
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := (&http.Client{Transport: credential.Transport(standSends{traffic})}).Do(request)
		if err != nil {
			return 0, "", err
		}
		defer response.Body.Close()
		var answer listenerwire.SendResponse
		if response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&answer) != nil {
			t.Fatal("the listener answered the send HTTP 200 with no send response")
		}
		return response.StatusCode, answer.EventID, nil
	}

	wrongHome, wrongKey := t.TempDir(), ciphertest.NewSigningKey(t)
	wrongLogin := ui.DeviceLogin(t, wrongKey, person, "device-login-stand-wrong-code")
	wrongApproval := logins.approve(t, wrongLogin.UserCode, otherUserCode(wrongLogin.UserCode))
	wrongToken, wrongRedeemed := ui.DeviceToken(t, wrongKey, wrongLogin)
	if wrongToken != nil {
		writeStandLogin(t, wrongHome, brokerURL, wrongKey, wrongToken)
	}
	var pending *oauth2.RetrieveError
	stillPending := wrongToken == nil && errors.As(wrongRedeemed, &pending) && pending.ErrorCode == "authorization_pending"
	_, statErr := os.Stat(standLoginPath(wrongHome))
	before := traffic.read()
	status, _, err := send(wrongHome)
	wrongSent := traffic.read().since(before)
	wrongStored, wrongDelivered := stored(), recipient.Frames()
	if wrongApproval.status != http.StatusForbidden || wrongApproval.code != "CODE_MISMATCH" || !stillPending || !errors.Is(statErr, os.ErrNotExist) ||
		err == nil || status != 0 || wrongSent != (standCounts{}) || wrongStored != 0 || wrongDelivered != 0 {
		t.Fatalf("the wrong device code: approval HTTP %d %q, redemption still pending %t, login file written %t, send failed %t with HTTP %d, client requests %+v, stored %d, delivered %d; "+
			"want HTTP 403 CODE_MISMATCH, a pending redemption, no login file, a failed send with no HTTP answer, no token request or send, and nothing stored or delivered",
			wrongApproval.status, wrongApproval.code, stillPending, !errors.Is(statErr, os.ErrNotExist), err != nil, status, wrongSent, wrongStored, wrongDelivered)
	}
	step("the wrong device code: approval HTTP %d %s, redemption pending, no login file, client requests %+v, stored %d, delivered %d",
		wrongApproval.status, wrongApproval.code, wrongSent, wrongStored, wrongDelivered)

	home, key := t.TempDir(), ciphertest.NewSigningKey(t)
	login := ui.DeviceLogin(t, key, person, "device-login-stand")
	step("the test's ciphertest.Client fixture started the device login at cipherd, not the Go client's own login flow")
	approval := logins.approve(t, login.UserCode, login.UserCode)
	if approval.status != http.StatusOK || approval.credentialID == "" {
		t.Fatalf("the person's approval of the shown code answered HTTP %d %q, want 200 with a credential", approval.status, approval.code)
	}
	step("the test person approved the login at cipherd")
	token, err := ui.DeviceToken(t, key, login)
	if err != nil || token == nil {
		t.Fatal("cipherd did not redeem the approved login")
	}
	if writeStandLogin(t, home, brokerURL, key, token) != approval.credentialID {
		t.Fatal("cipherd redeemed the login for another credential than the one the person approved")
	}
	step("the approved login is in the scratch HOME's device-login file")

	before = traffic.read()
	status, event, err := send(home)
	sent := traffic.read().since(before)
	if err == nil && status == http.StatusOK {
		testwait.Until(t, "the recipient's stand-in to take the message", func() (int, bool) {
			frames := recipient.Frames()
			return frames, frames > 0
		})
	}
	events := deliveredEvents()
	approvedStored, approvedDelivered, approvedFrames := stored(), len(events), taken
	if err != nil || status != http.StatusOK || event == "" || sent.sends != 1 || approvedStored != 1 || approvedDelivered != 1 || events[event] != 1 {
		t.Fatalf("the listener did not take the message once: send failed %t with HTTP %d, event named %t, client sends %d, stored %d, delivered events %d, frames of the sent event %d (frames %d); "+
			"want HTTP 200 for one send, one stored message, and one frame, of its event",
			err != nil, status, event != "", sent.sends, approvedStored, approvedDelivered, events[event], approvedFrames)
	}
	if sent.exchanges != 1 || sent.exchangeCredentials != 1 || sent.refreshes != 0 || sent.otherTokenRequests != 0 {
		t.Fatalf("the approved login's send made client token requests %+v, want one exchange that yields a credential and no refresh", sent)
	}
	step("the client's send: HTTP %d, client requests %+v, stored %d, delivered events %d", status, sent, approvedStored, approvedDelivered)

	revokeStatus, revokeState := logins.revoke(t, approval.credentialID)
	if revokeStatus != http.StatusOK || revokeState != "revoked" {
		t.Fatalf("the revoke of the approved login answered HTTP %d state %q, want 200 revoked", revokeStatus, revokeState)
	}
	step("cipherd revoked the login: HTTP %d state %s", revokeStatus, revokeState)

	before = traffic.read()
	status, _, err = send(home)
	after := traffic.read().since(before)
	events = deliveredEvents()
	newStored, newDelivered := stored()-approvedStored, len(events)-approvedDelivered
	ended, final := errors.Is(err, cipherclient.ErrDeviceLoginEnded), cipherclient.IsFinalRefusal(err)
	if err == nil || status != 0 || !ended || !final || after.grants() != 0 || after.exchanges+after.refreshes < 1 || after.exchanges > 1 || after.refreshes > 1 ||
		after.otherTokenRequests != 0 || after.sends != 0 || newStored != 0 || newDelivered != 0 {
		t.Fatalf("the trade after the revoke: send failed %t with HTTP %d, ended login %t, final refusal %t, client requests %+v, new stored %d, new delivered events %d; "+
			"want the final ended-login refusal after at most one refused exchange and one refused refresh (at least one of them), no grant, no send, and nothing new stored or delivered",
			err != nil, status, ended, final, after, newStored, newDelivered)
	}
	if finalFrames := events[event]; finalFrames != 1 || taken != approvedFrames {
		t.Fatalf("the listener did not take the message once: by the test's end the recipient took %d frames of the sent event and %d frames in all, want one of each",
			finalFrames, taken)
	}
	step("C_DEVICE_LOGIN_STAND_DONE wrong_code_token_posts=%d wrong_code_grants=%d wrong_code_sends=%d wrong_code_stored=%d wrong_code_delivered=%d "+
		"approved_token_posts=%d approved_grants=%d approved_sends=%d approved_stored=%d approved_delivered_events=%d "+
		"revoked_exchanges=%d revoked_refreshes=%d revoked_grants=%d revoked_sends=%d revoked_new_stored=%d revoked_new_delivered_events=%d ended_login=%t final_refusal=%t "+
		"sent_event_frames_at_end=%d frames_at_end=%d",
		wrongSent.tokenPosts(), wrongSent.grants(), wrongSent.sends, wrongStored, wrongDelivered,
		sent.tokenPosts(), sent.grants(), sent.sends, approvedStored, approvedDelivered,
		after.exchanges, after.refreshes, after.grants(), after.sends, newStored, newDelivered, ended, final,
		events[event], taken)
}

type standCounts struct {
	exchanges, exchangeCredentials, refreshes, refreshCredentials, otherTokenRequests, sends int
}

func (c standCounts) since(before standCounts) standCounts {
	return standCounts{
		exchanges: c.exchanges - before.exchanges, exchangeCredentials: c.exchangeCredentials - before.exchangeCredentials,
		refreshes: c.refreshes - before.refreshes, refreshCredentials: c.refreshCredentials - before.refreshCredentials,
		otherTokenRequests: c.otherTokenRequests - before.otherTokenRequests, sends: c.sends - before.sends,
	}
}

func (c standCounts) tokenPosts() int { return c.exchanges + c.refreshes + c.otherTokenRequests }

func (c standCounts) grants() int { return c.exchangeCredentials + c.refreshCredentials }

type standTraffic struct {
	base   http.RoundTripper
	broker string

	mu     sync.Mutex
	counts standCounts
}

func (s *standTraffic) read() standCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts
}

func (s *standTraffic) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != s.broker || r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" {
		return s.base.RoundTrip(r)
	}
	var form []byte
	if r.Body != nil {
		read, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return nil, errors.New("the stand could not read a token request's form")
		}
		form = read
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(bytes.NewReader(form))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(form)), nil }
	}
	values, _ := url.ParseQuery(string(form))
	response, err := s.base.RoundTrip(r)
	issued := err == nil && response.StatusCode == http.StatusOK
	s.mu.Lock()
	defer s.mu.Unlock()
	switch values.Get("grant_type") {
	case exchangeGrantType:
		s.counts.exchanges++
		if issued {
			s.counts.exchangeCredentials++
		}
	case refreshGrantType:
		s.counts.refreshes++
		if issued {
			s.counts.refreshCredentials++
		}
	default:
		s.counts.otherTokenRequests++
	}
	return response, err
}

type standSends struct{ *standTraffic }

func (s standSends) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.counts.sends++
	s.mu.Unlock()
	return s.base.RoundTrip(r)
}

type standApproval struct {
	status             int
	code, credentialID string
}

type standLogins struct {
	ui       *ciphertest.Client
	approved []string
	revoked  map[string]bool
}

func (l *standLogins) approve(t *testing.T, shown, typed string) standApproval {
	t.Helper()
	status, body := l.ui.UI(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]string{"code": shown})
	var record struct {
		ID string `json:"record_id"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &record) != nil || record.ID == "" {
		t.Fatalf("the lookup of the pending machine login answered HTTP %d, want 200 with its record", status)
	}
	status, body = l.ui.UI(t, http.MethodPost, "/v1/credential-requests/"+record.ID+"/approve", map[string]string{"approver": person, "code": typed})
	var answer struct {
		Code         string `json:"code"`
		CredentialID string `json:"credential_id"`
	}
	if json.Unmarshal(body, &answer) != nil {
		t.Fatalf("the approval answered HTTP %d with a body that is not JSON", status)
	}
	if status == http.StatusOK && answer.CredentialID != "" {
		l.approved = append(l.approved, answer.CredentialID)
	}
	return standApproval{status: status, code: answer.Code, credentialID: answer.CredentialID}
}

func (l *standLogins) revoke(t *testing.T, credentialID string) (int, string) {
	t.Helper()
	status, body := l.ui.UI(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver", map[string]string{"approver": person})
	var answer struct {
		State string `json:"state"`
	}
	if json.Unmarshal(body, &answer) == nil && status == http.StatusOK && answer.State == "revoked" {
		l.revoked[credentialID] = true
	}
	return status, answer.State
}

func otherUserCode(code string) string {
	other := "B"
	if strings.EqualFold(code[:1], other) {
		other = "C"
	}
	return other + code[1:]
}

func standLoginPath(home string) string {
	return filepath.Join(home, ".config", "legion", "device-login.json")
}

func writeStandLogin(t *testing.T, home, broker string, key *ecdsa.PrivateKey, token *oauth2.Token) (credentialID string) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not encode the login's key")
	}
	credentialID, _ = token.Extra("credential_id").(string)
	expiresText, _ := token.Extra("credential_expires_at").(string)
	expires, expiresErr := time.Parse(time.RFC3339, expiresText)
	life, _ := token.Extra("expires_in").(float64)
	if credentialID == "" || expiresErr != nil || token.RefreshToken == "" || token.AccessToken == "" || life <= 0 {
		t.Fatal("cipherd redeemed the login without a credential, its end, a refresh token or an access token's life")
	}
	iso := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	data, err := json.Marshal(struct {
		Key               string  `json:"key"`
		CredentialID      string  `json:"credential_id"`
		RefreshToken      string  `json:"refresh_token"`
		ExpiresAt         string  `json:"expires_at"`
		Broker            string  `json:"broker"`
		AccessToken       string  `json:"access_token"`
		AccessExpiresAt   string  `json:"access_expires_at"`
		AccessLifeSeconds float64 `json:"access_life_seconds"`
	}{
		Key: base64.StdEncoding.EncodeToString(der), CredentialID: credentialID, RefreshToken: token.RefreshToken,
		ExpiresAt: iso(expires), Broker: broker, AccessToken: token.AccessToken,
		AccessExpiresAt: iso(token.Expiry), AccessLifeSeconds: life,
	})
	if err != nil {
		t.Fatal("could not encode the device-login file")
	}
	path := standLoginPath(home)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatal("could not write the device-login file in the scratch HOME")
	}
	return credentialID
}
