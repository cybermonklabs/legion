package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type deviceMachine struct {
	rig    *ciphertest.Rig
	key    *ecdsa.PrivateKey
	config *oauth2.Config
	ctx    context.Context
}

func newDeviceMachine(t *testing.T, rig *ciphertest.Rig) *deviceMachine {
	t.Helper()
	key := newSigningKey(t)
	return &deviceMachine{
		rig: rig, key: key,
		config: &oauth2.Config{
			ClientID: oauthwire.ClientID, Scopes: []string{"machine"},
			Endpoint: oauth2.Endpoint{
				DeviceAuthURL: rig.URL + "/v1/oauth/device_authorization",
				TokenURL:      rig.URL + "/v1/oauth/token",
				AuthStyle:     oauth2.AuthStyleInParams,
			},
		},
		ctx: context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}),
	}
}

func (m *deviceMachine) thumbprint(t *testing.T) string {
	t.Helper()
	jkt, err := proof.Thumbprint(&m.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return jkt
}

func (m *deviceMachine) request(t *testing.T, loginHint, service string) string {
	t.Helper()
	return signMachineLoginRequest(t, m.key, m.rig.URL, loginHint, "example-host-devbox", service)
}

func (m *deviceMachine) authorize(request, dpopJKT string) (*oauth2.DeviceAuthResponse, error) {
	return m.config.DeviceAuth(m.ctx, oauth2.SetAuthURLParam("request", request), oauth2.SetAuthURLParam("dpop_jkt", dpopJKT))
}

func (m *deviceMachine) login(t *testing.T) *oauth2.DeviceAuthResponse {
	t.Helper()
	da, err := m.authorize(m.request(t, m.rig.Operator, ""), m.thumbprint(t))
	if err != nil {
		t.Fatalf("device authorization: %v", err)
	}
	return da
}

const firstPollWait = time.Second

func (m *deviceMachine) redeem(t *testing.T, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	t.Helper()
	ctx := context.WithValue(testwait.Context(t), oauth2.HTTPClient, m.ctx.Value(oauth2.HTTPClient))
	if !da.Expiry.IsZero() {
		deadline := da.Expiry.Add(-firstPollWait)
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("no device token request sent: the code is advertised to expire at %s, less than %s from now, before x/oauth2's first poll",
				da.Expiry.Format(time.RFC3339Nano), firstPollWait)
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	return ciphertest.RedeemDeviceCode(ctx, m.config, da)
}

func (m *deviceMachine) poll(t *testing.T, da *oauth2.DeviceAuthResponse) *oauth2.Token {
	t.Helper()
	tok, err := m.redeem(t, da)
	if err != nil {
		t.Fatalf("device token: %v", err)
	}
	return tok
}

func (m *deviceMachine) refresh(tok *oauth2.Token) (*oauth2.Token, error) {
	stale := *tok
	stale.Expiry = time.Now().Add(-time.Minute)
	return m.config.TokenSource(m.ctx, &stale).Token()
}

func approvedLogin(t *testing.T, rig *ciphertest.Rig) (*deviceMachine, *oauth2.Token, string) {
	t.Helper()
	m := newDeviceMachine(t, rig)
	da := m.login(t)
	credentialID := rig.DecideMachineLogin(t, da.UserCode, true)
	tok := m.poll(t, da)
	if got, _ := tok.Extra("credential_id").(string); got != credentialID {
		t.Fatalf("token credential_id = %v, want %s", tok.Extra("credential_id"), credentialID)
	}
	return m, tok, credentialID
}

func enrollSession(t *testing.T, rig *ciphertest.Rig, key *ecdsa.PrivateKey, credentialID string) (int, []byte) {
	t.Helper()
	sessionKey := newSigningKey(t)
	sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p, err := proof.SignLauncher(key, credentialID, http.MethodPost, rig.URL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return rig.Req(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p}, map[string]any{
		"kind": "session", "runtime_id": "session-" + uuid.NewString(), "operator": rig.Operator, "thumbprint": sessionThumbprint,
	})
}

func oauthErrorCode(t *testing.T, err error) (string, string) {
	t.Helper()
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want an OAuth error", err)
	}
	return re.ErrorCode, re.ErrorDescription
}

func TestADispatchSignInIsLookedUpApprovedAndListed(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	_, da, looked := openDispatchSignIn(t, rig, "a Dispatch session", []string{oauthwire.ScopePerson})
	if looked.State != "pending" || looked.DispatchScopes == nil || !slices.Equal(*looked.DispatchScopes, []string{oauthwire.ScopePerson}) {
		t.Fatalf("lookup = %+v, want a pending sign-in asking [person]", looked)
	}

	status, body := rig.UI(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": rig.Operator, "code": da.UserCode, "scopes": []string{}})
	credential := decode[struct {
		CredentialID string `json:"credential_id"`
	}](t, body).CredentialID
	if status != http.StatusOK || credential == "" {
		t.Fatalf("approve the Dispatch sign-in with no scope = %d %s, want 200 with a credential id", status, body)
	}

	status, body = rig.UI(t, http.MethodGet, "/v1/launcher-credentials?approver="+url.QueryEscape(rig.Operator), nil)
	if status != http.StatusOK {
		t.Fatalf("list the machine logins = %d: %s", status, body)
	}
	listed := decode[struct {
		Credentials []wireLauncherCredential `json:"credentials"`
	}](t, body).Credentials
	if len(listed) != 1 || listed[0].CredentialID != credential || listed[0].DispatchScopes == nil || len(*listed[0].DispatchScopes) != 0 ||
		listed[0].Reason != "a Dispatch session" {
		t.Fatalf("the machine-login list = %+v, want the sign-in holding the empty approval and the reason its request signed", listed)
	}

	status, body = rig.UI(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": da.UserCode})
	if status != http.StatusOK {
		t.Fatalf("the issued sign-in's lookup = %d: %s", status, body)
	}
	if issued := decode[wireRecord](t, body); issued.State != "approved" || issued.DispatchScopes == nil || !slices.Equal(*issued.DispatchScopes, []string{oauthwire.ScopePerson}) {
		t.Fatalf("the issued sign-in's lookup = %+v, want approved and still the scopes it asked, [person]", issued)
	}
}

func TestADeviceLoginIsApprovedThroughDispatchsRoutesAndIssuesACredential(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	da := m.login(t)
	if da.VerificationURIComplete != "" || da.VerificationURI != ciphertest.MachineLoginURL {
		t.Fatalf("verification_uri = %q, verification_uri_complete = %q; want %q and none", da.VerificationURI, da.VerificationURIComplete, ciphertest.MachineLoginURL)
	}

	status, body := rig.UI(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": da.UserCode})
	if status != http.StatusOK {
		t.Fatalf("lookup = %d: %s", status, body)
	}
	looked := decode[wireRecord](t, body)
	if looked.State != "pending" || looked.Approver != rig.Operator || len(looked.Identifiers) != 1 || looked.Identifiers[0] != "example-host-devbox" {
		t.Fatalf("lookup = %+v, want a pending login for example-host-devbox approved by %s", looked, rig.Operator)
	}

	status, body = rig.UI(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": rig.Operator, "code": da.UserCode})
	if status != http.StatusOK {
		t.Fatalf("approve = %d: %s", status, body)
	}
	approved := decode[struct {
		CredentialID *string `json:"credential_id"`
	}](t, body)
	if approved.CredentialID == nil {
		t.Fatalf("approve = %s, want a credential id", body)
	}
	moved, err := rig.Store.Pool.Exec(testwait.Context(t), `update launcher_credentials set expires_at = expires_at - interval '1 minute' where id = $1`, *approved.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	if n := moved.RowsAffected(); n != 1 {
		t.Fatalf("moving credential %s's expiry a minute earlier updated %d rows, want 1", *approved.CredentialID, n)
	}

	tok := m.poll(t, da)
	if tok.AccessToken == "" || tok.RefreshToken == "" {
		t.Fatalf("token = %+v, want an access and a refresh token", tok)
	}
	if got, _ := tok.Extra("credential_id").(string); got != *approved.CredentialID {
		t.Fatalf("token credential_id = %v, want %s", tok.Extra("credential_id"), *approved.CredentialID)
	}
	var minted time.Time
	if err := rig.Store.Pool.QueryRow(context.Background(), `select expires_at from launcher_credentials where id=$1`, *approved.CredentialID).Scan(&minted); err != nil {
		t.Fatal(err)
	}
	raw, _ := tok.Extra("credential_expires_at").(string)
	if at, err := time.Parse(time.RFC3339, raw); err != nil || !at.Equal(minted.Truncate(time.Second)) && !at.Equal(minted) {
		t.Fatalf("token credential_expires_at = %q, want the minted credential's %s", raw, minted)
	}

	if status, body := enrollSession(t, rig, m.key, *approved.CredentialID); status != http.StatusCreated {
		t.Fatalf("POST /v1/enrollments with the login's credential = %d: %s", status, body)
	}
}

func TestADeviceLoginsCodeIsTypedAsAPersonTypesIt(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	da := m.login(t)
	typed := strings.ToLower(strings.Replace(da.UserCode, "-", " ", 1))
	status, body := rig.UI(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": typed})
	if status != http.StatusOK {
		t.Fatalf("lookup(%q) = %d: %s", typed, status, body)
	}
	looked := decode[wireRecord](t, body)
	status, body = rig.UI(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": rig.Operator, "code": typed})
	if status != http.StatusOK {
		t.Fatalf("approve(%q) = %d: %s", typed, status, body)
	}
	if tok := m.poll(t, da); tok.RefreshToken == "" {
		t.Fatalf("token after approving %q = %+v, want a refresh token", typed, tok)
	}
}

func TestADeviceRequestObjectIsSingleUse(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	request := m.request(t, rig.Operator, "")
	if _, err := m.authorize(request, m.thumbprint(t)); err != nil {
		t.Fatalf("first device authorization: %v", err)
	}
	_, err := m.authorize(request, m.thumbprint(t))
	if code, desc := oauthErrorCode(t, err); code != "invalid_request" || !strings.HasPrefix(desc, "REQUEST_INVALID: ") {
		t.Fatalf("replayed request object = %s %q, want invalid_request REQUEST_INVALID", code, desc)
	}
}

func TestADeviceLoginsKeyMustBeItsRequestObjects(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	other := newDeviceMachine(t, rig)
	_, err := m.authorize(m.request(t, rig.Operator, ""), other.thumbprint(t))
	if code, desc := oauthErrorCode(t, err); code != "invalid_request" || !strings.HasPrefix(desc, "REQUEST_INVALID: ") {
		t.Fatalf("dpop_jkt of another key = %s %q, want invalid_request REQUEST_INVALID", code, desc)
	}
	var n int
	if err := rig.Store.Pool.QueryRow(context.Background(), `select count(*) from credential_requests`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("credential_requests after the refusal = %d (%v), want 0", n, err)
	}
}

func TestARefreshMovesTheCredentialsExpiry(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	ctx := context.Background()
	if _, err := rig.Store.Pool.Exec(ctx, `alter table launcher_credentials alter column created_at set default now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	m, tok, credentialID := approvedLogin(t, rig)
	if _, err := rig.Store.Pool.Exec(ctx, `update launcher_credentials set expires_at = now() + interval '1 day' where id=$1`, credentialID); err != nil {
		t.Fatal(err)
	}
	var before time.Time
	if err := rig.Store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	refreshed, err := m.refresh(tok)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var expires, after time.Time
	if err := rig.Store.Pool.QueryRow(ctx, `select expires_at, clock_timestamp() from launcher_credentials where id=$1`, credentialID).Scan(&expires, &after); err != nil {
		t.Fatal(err)
	}
	lifetime := 7 * 24 * time.Hour
	if expires.Before(before.Add(lifetime)) || expires.After(after.Add(lifetime)) {
		t.Fatalf("expires_at after the refresh = %s, want %s past the refresh, from %s to %s", expires, lifetime, before.Add(lifetime), after.Add(lifetime))
	}
	if got, _ := refreshed.Extra("credential_id").(string); got != credentialID {
		t.Fatalf("refreshed credential_id = %v, want %s", refreshed.Extra("credential_id"), credentialID)
	}
	raw, _ := refreshed.Extra("credential_expires_at").(string)
	if at, err := time.Parse(time.RFC3339, raw); err != nil || at.Sub(expires).Abs() > time.Second {
		t.Fatalf("refreshed credential_expires_at = %q, want %s", raw, expires)
	}
	status, body := rig.UI(t, http.MethodGet, "/v1/launcher-credentials?approver="+rig.Operator, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/launcher-credentials = %d: %s", status, body)
	}
	listed := decode[struct {
		Credentials []wireLauncherCredential `json:"credentials"`
	}](t, body)
	if len(listed.Credentials) != 1 || !listed.Credentials[0].ExpiresAt.Equal(expires) {
		t.Fatalf("listed = %+v, want the one login expiring %s", listed.Credentials, expires)
	}
}

func TestARevokedMachineRefusesItsNextCallAndItsRefresh(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	status, body := enrollSession(t, rig, m.key, credentialID)
	if status != http.StatusCreated {
		t.Fatalf("enroll = %d: %s", status, body)
	}
	enrollmentID := decode[struct {
		ID string `json:"enrollment_id"`
	}](t, body).ID

	status, body = rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver", map[string]any{"approver": rig.Operator})
	if status != http.StatusOK {
		t.Fatalf("revoke = %d: %s", status, body)
	}
	if status, body := enrollSession(t, rig, m.key, credentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("enroll after the revoke = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	var live int
	if err := rig.Store.Pool.QueryRow(context.Background(), `select count(*) from enrollments where launcher_credential_id=$1 and revoked_at is null`, credentialID).Scan(&live); err != nil || live != 0 {
		t.Fatalf("live sessions of the revoked login = %d (%v), want 0 (enrollment %s)", live, err, enrollmentID)
	}
	_, err := m.refresh(tok)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("refresh after the revoke = %s, want invalid_grant", code)
	}
}

func TestReusingARotatedRefreshTokenRevokesTheMachine(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	if status, body := enrollSession(t, rig, m.key, credentialID); status != http.StatusCreated {
		t.Fatalf("enroll = %d: %s", status, body)
	}
	if _, err := m.refresh(tok); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if left := storetest.EndedRights(t, rig.Store.Pool); len(left) != 0 {
		t.Errorf("a renewal leaves the ended rights %q, want none: the login goes on", left)
	}
	ctx := context.Background()
	if _, err := rig.Store.Pool.Exec(ctx, `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatal(err)
	}
	_, err := m.refresh(tok)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("replaying the rotated token = %s, want invalid_grant", code)
	}
	var request string
	if err := rig.Store.Pool.QueryRow(ctx, `select distinct request_id from oauth_refresh_tokens where credential_id = $1`, credentialID).Scan(&request); err != nil {
		t.Fatal(err)
	}
	if left, want := storetest.EndedRights(t, rig.Store.Pool), []string{"credential " + credentialID + " credential_revoked", "token " + request + " token_revoked"}; !slices.Equal(left, want) {
		t.Errorf("the reuse leaves the ended rights %q, want %q", left, want)
	}
	if status, body := enrollSession(t, rig, m.key, credentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("enroll after the reuse = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	var live int
	if err := rig.Store.Pool.QueryRow(ctx, `select count(*) from enrollments where launcher_credential_id=$1 and revoked_at is null`, credentialID).Scan(&live); err != nil || live != 0 {
		t.Fatalf("live sessions after the reuse = %d (%v), want 0", live, err)
	}
	var actor string
	if err := rig.Store.Pool.QueryRow(ctx, `select actor from audit where kind='launcher_credential.revoked' and detail->>'credential_id'=$1`, credentialID).Scan(&actor); err != nil || actor != "broker:refresh-token-reuse" {
		t.Fatalf("revoke audit actor = %q (%v), want broker:refresh-token-reuse", actor, err)
	}
	if n := activeTokens(t, rig, credentialID); n != 0 {
		t.Fatalf("active tokens after the reuse = %d, want 0", n)
	}
}

type rewriteTo struct{ base *url.URL }

func (r rewriteTo) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Host = req.URL.Host
	if req.Host != "" {
		out.Host = req.Host
	}
	out.URL.Scheme, out.URL.Host = r.base.Scheme, r.base.Host
	return http.DefaultTransport.RoundTrip(out)
}

func (m *deviceMachine) refreshAt(t *testing.T, tok *oauth2.Token, target, host string, headers map[string]string) (int, string) {
	t.Helper()
	base, err := url.Parse(m.rig.URL)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}, "client_id": {oauthwire.ClientID}}
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := cipherclient.NewDPoPTransport(m.key, rewriteTo{base: base}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Error
}

func TestTheTokenEndpointChecksDPoPAgainstThePublicURL(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, _ := approvedLogin(t, rig)
	if status, code := m.refreshAt(t, tok, rig.URL+"/v1/oauth/token", "broker.internal:8080", nil); status != http.StatusOK {
		t.Fatalf("refresh with a proof of the public URL behind a Host-rewriting hop = %d %s, want 200", status, code)
	}
	m2, tok2, _ := approvedLogin(t, rig)
	status, code := m2.refreshAt(t, tok2, "https://attacker.example/v1/oauth/token", "attacker.example",
		map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "attacker.example"})
	if status != http.StatusBadRequest || code != "invalid_dpop_proof" {
		t.Fatalf("refresh with a proof of another host = %d %s, want 400 invalid_dpop_proof", status, code)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnrefreshedLoginLapses(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	ctx := context.Background()
	if _, err := rig.Store.Pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 minute' where id=$1`, credentialID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Store.Pool.Exec(ctx, `update oauth_refresh_tokens set expires_at = now() - interval '1 minute' where credential_id=$1`, credentialID); err != nil {
		t.Fatal(err)
	}
	if status, body := enrollSession(t, rig, m.key, credentialID); status != http.StatusUnauthorized {
		t.Fatalf("enroll after the lapse = %d %s, want 401", status, body)
	}
	_, err := m.refresh(tok)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("refresh after the lapse = %s, want invalid_grant", code)
	}
}

func TestARefreshOfALapsedCredentialIsRefused(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	if _, err := rig.Store.Pool.Exec(context.Background(), `update launcher_credentials set expires_at = now() - interval '1 minute' where id=$1`, credentialID); err != nil {
		t.Fatal(err)
	}
	_, err := m.refresh(tok)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("refresh of a lapsed credential = %s, want invalid_grant", code)
	}
}

func TestADeviceCodeOfARevokedLoginIsRefused(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	da := m.login(t)
	credentialID := rig.DecideMachineLogin(t, da.UserCode, true)
	status, body := rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver", map[string]any{"approver": rig.Operator})
	if status != http.StatusOK {
		t.Fatalf("revoke = %d: %s", status, body)
	}
	_, err := m.redeem(t, da)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("poll of a revoked login = %s, want invalid_grant", code)
	}
	var active int
	if err := rig.Store.Pool.QueryRow(context.Background(), `select (select count(*) from oauth_refresh_tokens where credential_id=$1 and active)
		+ (select count(*) from oauth_access_tokens where credential_id=$1 and active)`, credentialID).Scan(&active); err != nil || active != 0 {
		t.Fatalf("active token rows of the revoked login = %d (%v), want 0", active, err)
	}
}

func TestADeniedDeviceLoginIsAccessDenied(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m := newDeviceMachine(t, rig)
	da := m.login(t)
	rig.DecideMachineLogin(t, da.UserCode, false)
	_, err := m.redeem(t, da)
	if code, _ := oauthErrorCode(t, err); code != "access_denied" {
		t.Fatalf("poll of a denied login = %s, want access_denied", code)
	}
}

// If this test fails because it is brittle, delete it.
func TestADeviceLoginSpendsItsPersonsBucket(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	for i := range 6 {
		m := newDeviceMachine(t, rig)
		_, err := m.authorize(m.request(t, rig.Operator, ""), m.thumbprint(t))
		if i < 5 {
			if err != nil {
				t.Fatalf("device authorization %d: %v", i+1, err)
			}
			continue
		}
		var re *oauth2.RetrieveError
		if !errors.As(err, &re) || re.Response.StatusCode != http.StatusTooManyRequests || !strings.HasPrefix(re.ErrorDescription, "RATE_LIMITED: ") || re.Response.Header.Get("Retry-After") == "" {
			t.Fatalf("sixth device authorization = %v, want 429 RATE_LIMITED with Retry-After", err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestDeviceLoginsNeedOnlyTheirTransactionsConnection(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t, ciphertest.WithPoolMaxConns(2))
	ctx := context.Background()
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, rig.Store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	watch := connect()
	holder, err := connect().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table oauth_device_codes in share mode`); err != nil {
		t.Fatal(err)
	}

	bounded := testwait.Context(t)
	client := func(m *deviceMachine) context.Context {
		return context.WithValue(bounded, oauth2.HTTPClient, &http.Client{Transport: cipherclient.NewDPoPTransport(m.key, http.DefaultTransport)})
	}
	logins := make(chan error, 3)
	for i := range 3 {
		m := newDeviceMachine(t, rig)
		request := m.request(t, fmt.Sprintf("person%d@example.com", i), "")
		jkt := m.thumbprint(t)
		go func() {
			_, err := m.config.DeviceAuth(client(m), oauth2.SetAuthURLParam("request", request), oauth2.SetAuthURLParam("dpop_jkt", jkt))
			logins <- err
		}()
	}
	storetest.AwaitLockWaiters(t, watch, holder, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	health := make(chan error, 1)
	go func() {
		request, err := http.NewRequestWithContext(bounded, http.MethodGet, rig.URL+"/healthz", nil)
		if err != nil {
			health <- err
			return
		}
		resp, err := http.DefaultClient.Do(request)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
		}
		health <- err
	}()
	for range 3 {
		if err := testwait.Receive(t, "a device authorization on the two-connection pool to answer", logins); err != nil {
			t.Errorf("device authorization on a two-connection pool: %v", err)
		}
	}
	if err := testwait.Receive(t, "/healthz to answer while the logins ran", health); err != nil {
		t.Errorf("/healthz while the logins ran: %v", err)
	}
}

func lockCredential(t *testing.T, rig *ciphertest.Rig, credentialID string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	var locked bool
	if err := tx.QueryRow(ctx, `select true from launcher_credentials where id=$1 for no key update`, credentialID).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	return tx
}

func revokeAsync(rig *ciphertest.Rig, credentialID string) <-chan int {
	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, rig.URL+"/v1/launcher-credentials/"+credentialID+"/revoke-by-approver",
			strings.NewReader(`{"approver":"`+rig.Operator+`"}`))
		req.Header.Set("Authorization", "Bearer "+rig.UIToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	return done
}

type refreshResult struct {
	tok *oauth2.Token
	err error
}

func refreshAsync(m *deviceMachine, tok *oauth2.Token) <-chan refreshResult {
	done := make(chan refreshResult, 1)
	go func() {
		refreshed, err := m.refresh(tok)
		done <- refreshResult{refreshed, err}
	}()
	return done
}

func activeTokens(t *testing.T, rig *ciphertest.Rig, credentialID string) int {
	t.Helper()
	var n int
	if err := rig.Store.Pool.QueryRow(context.Background(), `select (select count(*) from oauth_access_tokens where credential_id=$1 and active)
		+ (select count(*) from oauth_refresh_tokens where credential_id=$1 and active)`, credentialID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestARevokeQueuedBehindARefreshEndsItsNewTokens(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	holder := lockCredential(t, rig, credentialID)
	refreshed := refreshAsync(m, tok)
	storetest.AwaitLockWaiters(t, rig.Store.Pool, holder, 1)
	revoked := revokeAsync(rig, credentialID)
	storetest.AwaitLockWaiters(t, rig.Store.Pool, holder, 2)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := testwait.Receive(t, "the refresh ahead of the revoke to answer", refreshed)
	if r.err != nil {
		t.Fatalf("refresh ahead of the revoke: %v", r.err)
	}
	if status := testwait.Receive(t, "the revoke behind the refresh to answer", revoked); status != http.StatusOK {
		t.Fatalf("revoke behind the refresh = %d, want 200", status)
	}
	if n := activeTokens(t, rig, credentialID); n != 0 {
		t.Fatalf("active tokens of the revoked login = %d, want 0", n)
	}
	_, err := m.refresh(r.tok)
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("refresh with the token issued before the revoke = %s, want invalid_grant", code)
	}
}

func TestARefreshQueuedBehindARevokeIsRefused(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	holder := lockCredential(t, rig, credentialID)
	revoked := revokeAsync(rig, credentialID)
	storetest.AwaitLockWaiters(t, rig.Store.Pool, holder, 1)
	refreshed := refreshAsync(m, tok)
	storetest.AwaitLockWaiters(t, rig.Store.Pool, holder, 2)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := testwait.Receive(t, "the revoke ahead of the refresh to answer", revoked); status != http.StatusOK {
		t.Fatalf("revoke ahead of the refresh = %d, want 200", status)
	}
	r := testwait.Receive(t, "the refresh behind the revoke to answer", refreshed)
	if code, _ := oauthErrorCode(t, r.err); code != "invalid_grant" {
		t.Fatalf("refresh behind the revoke = %s, want invalid_grant", code)
	}
	if n := activeTokens(t, rig, credentialID); n != 0 {
		t.Fatalf("active tokens of the revoked login = %d, want 0", n)
	}
}

// post sends body as Dispatch's page does, and fails unless the broker answers 200.
func post(ctx context.Context, rig *ciphertest.Rig, path, contentType, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rig.URL+path, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+rig.UIToken)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if answer, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s = %d %s (%v), want 200", path, resp.StatusCode, answer, err)
	}
	return nil
}

// refused refreshes with tok, and fails unless the broker answers invalid_grant.
func (m *deviceMachine) refused(tok *oauth2.Token) error {
	_, err := m.refresh(tok)
	var re *oauth2.RetrieveError
	if !errors.As(err, &re) || re.ErrorCode != "invalid_grant" {
		return fmt.Errorf("the refresh answers %v, want invalid_grant", err)
	}
	return nil
}

// usedRefreshTokens is a login that has refreshed twice, whose first two refresh tokens are past their
// grace: each of these counts as reused when it comes again.
func usedRefreshTokens(t *testing.T, rig *ciphertest.Rig) (m *deviceMachine, oldest, older, latest *oauth2.Token, credentialID string) {
	t.Helper()
	m, oldest, credentialID = approvedLogin(t, rig)
	older, err := m.refresh(oldest)
	if err != nil {
		t.Fatalf("the first refresh: %v", err)
	}
	if latest, err = m.refresh(older); err != nil {
		t.Fatalf("the second refresh: %v", err)
	}
	if _, err := rig.Store.Pool.Exec(testwait.Context(t), `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where grace_until is not null`); err != nil {
		t.Fatal(err)
	}
	return m, oldest, older, latest, credentialID
}

func TestARefreshTokenAndAnEndOfItsLoginNeverBlockEachOther(t *testing.T) {
	t.Parallel()
	const theLogin = `select 1 from launcher_credentials where id = $1 for no key update`
	const itsToken = `select 1 from oauth_access_tokens where credential_id = $1 and active for no key update`
	type login struct {
		rig                   *ciphertest.Rig
		m                     *deviceMachine
		oldest, older, latest *oauth2.Token
		id                    string
	}
	revoke := func(ctx context.Context, l login) error {
		return post(ctx, l.rig, "/v1/launcher-credentials/"+l.id+"/revoke-by-approver", "application/json", `{"approver":"`+l.rig.Operator+`"}`)
	}
	account := func(ctx context.Context, l login) error {
		return post(ctx, l.rig, "/v1/person-subjects/revoke", "application/json", fmt.Sprintf(
			`{"person":%q,"issuer":%q,"subject":%q,"holder_subject":%q,"session_generation":1}`,
			l.rig.Operator, googleIssuer, accountOf(l.rig.Operator).Subject, holderOf(l.rig.Operator).Subject))
	}
	oldest := func(_ context.Context, l login) error { return l.m.refused(l.oldest) }
	for name, c := range map[string]struct {
		hold          string
		first, second func(ctx context.Context, l login) error
	}{
		"a used token behind the revoke of its login": {theLogin, revoke, oldest},
		"a used token behind the end of the account":  {itsToken, account, oldest},
		"a used token behind another used one":        {theLogin, func(_ context.Context, l login) error { return l.m.refused(l.older) }, oldest},
		"a refresh behind the end of the account":     {itsToken, account, func(_ context.Context, l login) error { return l.m.refused(l.latest) }},
		"a revoked token behind the end of the account": {itsToken, account, func(ctx context.Context, l login) error {
			return post(ctx, l.rig, "/v1/oauth/revoke", "application/x-www-form-urlencoded", url.Values{
				"token": {l.latest.RefreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {oauthwire.ClientID},
			}.Encode())
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			l := login{rig: ciphertest.NewRig(t)}
			l.m, l.oldest, l.older, l.latest, l.id = usedRefreshTokens(t, l.rig)
			first, second := storetest.InTurn(t, l.rig.Store.Pool, func() error { return c.first(ctx, l) }, func() error { return c.second(ctx, l) }, c.hold, l.id)
			if first != nil || second != nil {
				t.Errorf("the first: %v; the second: %v; want each to end as it does alone", first, second)
			}
			var revoked bool
			if err := l.rig.Store.Pool.QueryRow(ctx, `select revoked_at is not null from launcher_credentials where id = $1`, l.id).Scan(&revoked); err != nil || !revoked {
				t.Errorf("the login has ended: %t (%v), want true", revoked, err)
			}
			if n := activeTokens(t, l.rig, l.id); n != 0 {
				t.Errorf("%d tokens of the login are live, want none", n)
			}
		})
	}
}

// A trade that stores a token of the login shares the login's row until it ends.
func TestALoginThatATradeSharesHoldsUpNoRefreshToken(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, oldest, _, latest, credentialID := usedRefreshTokens(t, rig)
	ctx := testwait.Context(t)
	trade, err := rig.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer trade.Rollback(ctx)
	if _, err := trade.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
		values ('traded', 'traded', '{}', $1, now() + interval '10 minutes')`, credentialID); err != nil {
		t.Fatalf("store a token of the login: %v", err)
	}
	if r := testwait.Receive(t, "the refresh to answer", refreshAsync(m, latest)); r.err != nil {
		t.Errorf("the refresh while a trade shares the login: %v", r.err)
	}
	reused := make(chan error, 1)
	go func() { reused <- m.refused(oldest) }()
	if err := testwait.Receive(t, "the used token to answer", reused); err != nil {
		t.Errorf("a used token while a trade shares the login: %v", err)
	}
	var actor string
	if err := rig.Store.Pool.QueryRow(ctx, `select actor from audit where kind = 'launcher_credential.revoked' and detail->>'credential_id' = $1`, credentialID).Scan(&actor); err != nil || actor != "broker:refresh-token-reuse" {
		t.Errorf("the login was ended by %q (%v), want broker:refresh-token-reuse", actor, err)
	}
}

func TestARetiredMachineLoginKeepsItsSessions(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, tok, credentialID := approvedLogin(t, rig)
	sessionKey := newSigningKey(t)
	sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p, err := proof.SignLauncher(m.key, credentialID, http.MethodPost, rig.URL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := rig.Req(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p}, map[string]any{
		"kind": "session", "runtime_id": "session-" + uuid.NewString(), "operator": rig.Operator, "thumbprint": sessionThumbprint,
	})
	if status != http.StatusCreated {
		t.Fatalf("enroll = %d: %s", status, body)
	}
	enrollmentID := decode[struct {
		ID string `json:"enrollment_id"`
	}](t, body).ID

	retire := func(key *ecdsa.PrivateKey, signer, target string) (int, []byte) {
		t.Helper()
		p, err := proof.SignLauncher(key, signer, http.MethodPost, rig.URL+"/v1/operator/machines/"+target+"/retire", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return rig.Req(t, http.MethodPost, "/v1/operator/machines/"+target+"/retire", map[string]string{"Proof": p}, nil)
	}
	other, _, otherID := approvedLogin(t, rig)
	if status, body := retire(other.key, otherID, credentialID); status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_CALLING_CREDENTIAL" {
		t.Fatalf("retire of another credential = %d %s, want 403 NOT_CALLING_CREDENTIAL", status, body)
	}
	if status, body := retire(m.key, credentialID, credentialID); status != http.StatusNoContent {
		t.Fatalf("retire = %d %s, want 204", status, body)
	}

	if status, body := enrollSession(t, rig, m.key, credentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("enroll after the retire = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	_, err = m.refresh(tok)
	if err == nil {
		t.Fatal("refresh after the retire succeeded")
	}
	if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
		t.Fatalf("refresh after the retire = %s, want invalid_grant", code)
	}
	if n := activeTokens(t, rig, credentialID); n != 0 {
		t.Fatalf("active tokens of the retired login = %d, want 0", n)
	}
	sp, err := proof.Sign(sessionKey, enrollmentID, http.MethodPost, rig.URL+"/v1/enrollments/"+enrollmentID+"/renew", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, body := rig.Req(t, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", map[string]string{"Proof": sp}, nil); status != http.StatusOK {
		t.Fatalf("the session's renew after its login retired = %d %s, want 200", status, body)
	}
	var revoked bool
	if err := rig.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null from launcher_credentials where id=$1`, credentialID).Scan(&revoked); err != nil || revoked {
		t.Fatalf("retired credential revoked = %v (%v), want not revoked", revoked, err)
	}
}

func TestARetiredLoginsRefreshTokensRevokeNothing(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	m, rotated, credentialID := approvedLogin(t, rig)
	latest, err := m.refresh(rotated)
	if err != nil {
		t.Fatalf("refresh before the retire: %v", err)
	}
	sessionKey := newSigningKey(t)
	sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	p, err := proof.SignLauncher(m.key, credentialID, http.MethodPost, rig.URL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := rig.Req(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p}, map[string]any{
		"kind": "session", "runtime_id": "session-" + uuid.NewString(), "operator": rig.Operator, "thumbprint": sessionThumbprint,
	})
	if status != http.StatusCreated {
		t.Fatalf("enroll = %d: %s", status, body)
	}
	enrollmentID := decode[struct {
		ID string `json:"enrollment_id"`
	}](t, body).ID
	rp, err := proof.SignLauncher(m.key, credentialID, http.MethodPost, rig.URL+"/v1/operator/machines/"+credentialID+"/retire", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, body := rig.Req(t, http.MethodPost, "/v1/operator/machines/"+credentialID+"/retire", map[string]string{"Proof": rp}, nil); status != http.StatusNoContent {
		t.Fatalf("retire = %d %s, want 204", status, body)
	}
	for _, c := range []struct {
		name string
		tok  *oauth2.Token
	}{{"latest", latest}, {"rotated", rotated}} {
		_, err := m.refresh(c.tok)
		if err == nil {
			t.Fatalf("refresh with the %s token after the retire succeeded", c.name)
		}
		if code, _ := oauthErrorCode(t, err); code != "invalid_grant" {
			t.Fatalf("refresh with the %s token after the retire = %s, want invalid_grant", c.name, code)
		}
		var revoked bool
		if err := rig.Store.Pool.QueryRow(context.Background(), `select revoked_at is not null from launcher_credentials where id=$1`, credentialID).Scan(&revoked); err != nil || revoked {
			t.Fatalf("after the %s token: retired credential revoked = %v (%v), want not revoked", c.name, revoked, err)
		}
		sp, err := proof.Sign(sessionKey, enrollmentID, http.MethodPost, rig.URL+"/v1/enrollments/"+enrollmentID+"/renew", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if status, body := rig.Req(t, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", map[string]string{"Proof": sp}, nil); status != http.StatusOK {
			t.Fatalf("after the %s token: the session's renew = %d %s, want 200", c.name, status, body)
		}
	}
}
