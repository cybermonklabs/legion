// packages/envoy/internal/cipher/ciphertest/rig_test.go

package ciphertest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestNewRigConnectsAndServesHealthz is the rig's own smoke test: NewRig migrates a real schema
// and mounts a real broker that answers its public healthz route.
func TestNewRigConnectsAndServesHealthz(t *testing.T) {
	rig := NewRig(t)
	var servingDatabase, servingLogin, adminDatabase, adminLogin string
	if err := rig.Store.Pool.QueryRow(t.Context(), `select current_database(), current_user`).Scan(&servingDatabase, &servingLogin); err != nil {
		t.Fatalf("read the serving connection's identity: %v", err)
	}
	if err := rig.Admin.QueryRow(t.Context(), `select current_database(), current_user`).Scan(&adminDatabase, &adminLogin); err != nil {
		t.Fatalf("read the administrator connection's identity: %v", err)
	}
	if servingDatabase != adminDatabase || servingLogin == adminLogin {
		t.Fatalf("serving uses %s as %s and administrator uses %s as %s; want separate logins on one database",
			servingDatabase, servingLogin, adminDatabase, adminLogin)
	}
	status, body := rig.Req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200: %s", status, body)
	}
}

// TestADeviceCodeIsRedeemedInOneRequestAndItsRefusalIsTheBrokersWords: each exchange
// RedeemDeviceCode makes is one token request, answered with what the broker said. A code not yet
// approved is refused authorization_pending at once, where a helper that polled would not answer
// until the binary's deadline; an approved code is a token pair with a refresh token and the
// credential the approval minted as its credential_id; the same code redeemed again is refused
// invalid_grant.
//
// The refusal of a pending code is asked of a code of its own. The broker answers slow_down to a
// pending code asked again within its five-second interval, so a pending poll followed at once by
// the approved code's own would read that, not the approval.
func TestADeviceCodeIsRedeemedInOneRequestAndItsRefusalIsTheBrokersWords(t *testing.T) {
	rig := NewRig(t)
	client := NewClient(t, rig.URL, strings.TrimPrefix(rig.URL, "http://"))
	client.UIToken, client.DPoP = rig.UIToken, cipherclient.NewDPoPTransport
	key := NewSigningKey(t)

	redeem := func(t *testing.T, da *oauth2.DeviceAuthResponse) (*oauth2.Token, *deviceTokenReply, error) {
		t.Helper()
		// Keep the broker's actual reply for diagnostics even if the helper drops part of it.
		reply := &deviceTokenReply{base: client.transport}
		client.transport = reply
		defer func() { client.transport = reply.base }()
		token, err := client.DeviceToken(t, key, da)
		if reply.requests != 1 {
			t.Errorf("sent %d token requests, want 1; last broker reply: %s", reply.requests, reply)
		}
		return token, reply, err
	}
	expectRefusal := func(t *testing.T, da *oauth2.DeviceAuthResponse, code string) {
		t.Helper()
		_, reply, err := redeem(t, da)
		var refusal *oauth2.RetrieveError
		if !errors.As(err, &refusal) || refusal.Response == nil ||
			refusal.Response.StatusCode != http.StatusBadRequest || refusal.ErrorCode != code {
			t.Errorf("broker answered %s; got %T (%v), want *oauth2.RetrieveError 400 %s", reply, err, err, code)
		}
	}

	t.Run("not yet approved", func(t *testing.T) {
		expectRefusal(t, client.DeviceLogin(t, key, rig.Operator, "pending-box"), "authorization_pending")
	})
	t.Run("approved, then redeemed again", func(t *testing.T) {
		da := client.DeviceLogin(t, key, rig.Operator, "device-code-box")
		credential := client.ApproveMachineLogin(t, rig.Operator, da.UserCode)
		token, reply, err := redeem(t, da)
		if err != nil || token == nil {
			t.Fatalf("broker answered %s; got %v, want a token pair", reply, err)
		}
		if token.AccessToken == "" || token.RefreshToken == "" || token.Extra("credential_id") != credential {
			t.Errorf("broker answered %s; got access_token present=%t, refresh_token present=%t, credential_id=%v; want both tokens and credential_id=%s",
				reply, token.AccessToken != "", token.RefreshToken != "", token.Extra("credential_id"), credential)
		}
		expectRefusal(t, da, "invalid_grant")
	})
}

// deviceTokenReply counts requests to the pinned broker and copies the last body as the helper
// reads it, without changing what the helper sees.
type deviceTokenReply struct {
	base     http.RoundTripper
	requests int
	status   int
	body     bytes.Buffer
}

func (r *deviceTokenReply) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests++
	r.status = 0
	r.body.Reset()
	resp, err := r.base.RoundTrip(req)
	if err == nil {
		r.status = resp.StatusCode
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.TeeReader(resp.Body, &r.body), resp.Body}
	}
	return resp, err
}

func (r *deviceTokenReply) String() string {
	if r.status == 0 {
		return "no HTTP response"
	}
	var body map[string]any
	if json.Unmarshal(r.body.Bytes(), &body) == nil {
		for _, field := range []string{"access_token", "refresh_token"} {
			if value, ok := body[field].(string); ok && value != "" {
				body[field] = "[redacted]"
			}
		}
		return fmt.Sprintf("%d %v", r.status, body)
	}
	return fmt.Sprintf("%d %s", r.status, &r.body)
}

// TestTheRigIssuesTokensOfTheLifeItIsGiven: a Rig built WithAccessLifetime issues access tokens
// of that life, which is what a trade's expires_in says, and one built without the option issues
// them for fifteen minutes, BROKER_ACCESS_TOKEN_SECONDS' default, as it always has.
//
// The OAuth library counts expires_in down from the moment it set the token's expiry to the
// moment it writes the answer, in whole seconds rounded down, so a trade answers the life it was
// given less the part of a second, or more, that the trade itself took: 419 for 420. The bound
// below is that: no more than the life, and no less than the life less the trade's own length,
// rounded up.
func TestTheRigIssuesTokensOfTheLifeItIsGiven(t *testing.T) {
	for _, c := range []struct {
		name    string
		options []Option
		want    int64
	}{
		{"WithAccessLifetime(420s)", []Option{WithAccessLifetime(420 * time.Second)}, 420},
		{"no option", nil, 900},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := NewRig(t, c.options...)
			before := time.Now()
			answer, _ := tradeAs(t, rig, ExchangeAccount)
			took := int64((time.Since(before) + time.Second - 1) / time.Second)
			if answer.ExpiresIn > c.want || answer.ExpiresIn < c.want-took {
				t.Fatalf("a trade at a Rig built with %s answered expires_in %d, want %d less at most the %ds the trade took", c.name, answer.ExpiresIn, c.want, took)
			}
		})
	}
}

// TestTheRigGrantsTheDaemonItsFixedSession: a pod of DaemonExchangeAccount trades its subject
// token, naming no session, for a token the broker reads back as the session
// legion-daemon:EXAMPLE of project EXAMPLE, acting for the Rig's Operator, which is the token a
// daemon writes Dispatch with; a pod of OtherProjectAccount trades for other-project-worker of
// project OTHER, for the same person.
func TestTheRigGrantsTheDaemonItsFixedSession(t *testing.T) {
	rig := NewRig(t)
	for _, c := range []struct {
		account, session, project string
	}{
		{DaemonExchangeAccount, "legion-daemon:EXAMPLE", "EXAMPLE"},
		{OtherProjectAccount, "other-project-worker", "OTHER"},
	} {
		_, read := tradeAs(t, rig, c.account)
		if !read.Active || read.Session != c.session || read.Person != rig.Operator ||
			read.ProjectScope != oauthwire.ProjectScopeNamed || len(read.Projects) != 1 || read.Projects[0] != c.project {
			t.Errorf("%s's token reads back as %+v, want a live token of session %s, person %s and the one project %s",
				c.account, read, c.session, rig.Operator, c.project)
		}
	}
}

// exchangeAnswer is what this file reads of a trade's answer.
type exchangeAnswer struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

// tradeAs is one trade at the Rig's token endpoint as a pod of account makes it: its subject
// token, naming no session, proved with a fresh key through cipherclient's DPoP signer. It
// answers the trade's answer and what the broker's introspection reads the minted token back as
// (Rig.Introspect), and fails t on any refusal.
func tradeAs(t *testing.T, rig *Rig, account string) (exchangeAnswer, oauthwire.Introspection) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {rig.MintSubjectToken(t, account, uuid.NewString())},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	proved := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	status, body := postForm(t, proved, rig.URL+cipherclient.TokenPath, form)
	var answer exchangeAnswer
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("%s's trade = %d %s, want 200 and an access token", account, status, body)
	}
	return answer, rig.Introspect(t, answer.AccessToken)
}

// postForm posts form to target through client, answering the status and the body.
func postForm(t *testing.T, client *http.Client, target string, form url.Values) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of POST %s: %v", target, err)
	}
	return response.StatusCode, body
}

// TestTheRigsRegistryServesThePolicysMetrics: Rig.Registry holds the policy's metrics as the
// broker's metrics port serves them. The rig's first load is one read="list" and refuses nothing;
// a reread of a secret the store holds without a value is one read="describe" and one
// broker_unservable_secrets series for it, a reread of a name the store does not hold adds none,
// and the reread after its value is put takes the series away.
func TestTheRigsRegistryServesThePolicysMetrics(t *testing.T) {
	rig := NewRig(t)
	scrape := func(metric string) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		rig.Registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		var samples strings.Builder
		for line := range strings.Lines(recorder.Body.String()) {
			if strings.HasPrefix(line, metric+"{") {
				samples.WriteString(line)
			}
		}
		return samples.String()
	}
	reread := func(name string, served bool) {
		t.Helper()
		status, body := rig.Reread(t, name)
		var answer struct {
			Served bool `json:"served"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer.Served != served {
			t.Fatalf("reread %s = %d %s, want 200 served=%t", name, status, body, served)
		}
	}
	unservable := `broker_unservable_secrets{secret="` + policytest.ID("LATER_KEY") + `",reason="` + policy.ReasonNoCurrentValue + `",owner="` + rig.Operator + `"} 1` + "\n"

	for _, step := range []struct {
		name               string
		act                func()
		reads, unservables string
	}{
		{"the first load", func() {}, `broker_policy_store_reads_total{read="list"} 1` + "\n", ""},
		{"a reread of a secret with no value", func() {
			rig.Secrets.Put(policytest.Secret("LATER_KEY", rig.Operator, policy.TierAgent, ""))
			reread("LATER_KEY", false)
		}, `broker_policy_store_reads_total{read="describe"} 1` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n", unservable},
		{"a reread of a name the store does not hold", func() { reread("NO_SUCH_KEY", false) },
			`broker_policy_store_reads_total{read="describe"} 2` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n", unservable},
		{"a reread once its value is put", func() {
			rig.Secrets.Put(policytest.Secret("LATER_KEY", rig.Operator, policy.TierAgent, "later-v1"))
			reread("LATER_KEY", true)
		}, `broker_policy_store_reads_total{read="describe"} 3` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n", ""},
	} {
		step.act()
		if got := scrape("broker_policy_store_reads_total"); got != step.reads {
			t.Fatalf("after %s the store reads are\n%s\nwant\n%s", step.name, got, step.reads)
		}
		if got := scrape("broker_unservable_secrets"); got != step.unservables {
			t.Fatalf("after %s broker_unservable_secrets reads\n%s\nwant\n%s", step.name, got, step.unservables)
		}
	}
}

// TestDecideApprovesAndDeniesOnTheBrokersPage: Rig.Decide signs Operator in to the rig's approval
// page and decides a pending TEST_SECRET request there, so the session's request is denied after a
// denial and granted after an approval (in that order, since a live grant would answer the next
// request at once).
func TestDecideApprovesAndDeniesOnTheBrokersPage(t *testing.T) {
	rig := NewRig(t)
	enrollmentID, key := rig.NewSession(t, rig.Operator)
	for _, approve := range []bool{false, true} {
		requestID, recordID := pendingRequest(t, rig, enrollmentID, key)
		rig.Decide(t, recordID, approve)
		want := "denied"
		if approve {
			want = "granted"
		}
		status, body := signed(t, rig, key, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
		var read struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK || read.State != want {
			t.Fatalf("request after Decide(approve=%t) = %d %s, want %s", approve, status, body, want)
		}
	}
}

// TestTheRigsIdentitiesStopReadingTheirIssuersWhenTheirTestEnds: a registry newIdentities boots
// for a test, naming a second cluster issuer whose discovery document it cannot read, reads that
// issuer again in the background (oidc.IssuerSet.Run) while the test runs, and stops once the test
// has ended (bootIdentities). A read that outlived its test went on to the closed issuer's
// address, where a later test's server on the same port counted a request it never made
// (INFRA-6469). The control is the read seen running inside the test, so a frame renamed from
// under issuerReadFrame fails the test rather than passing it. Named revert: boot on
// context.Background() (bootIdentities), and the read still runs after the test has ended.
func TestTheRigsIdentitiesStopReadingTheirIssuersWhenTheirTestEnds(t *testing.T) {
	second := oidctest.New(t)
	second.FailDiscovery(http.StatusServiceUnavailable)
	before := goroutinetest.Running(issuerReadFrame)
	var reads []uint64
	t.Run("a registry that cannot read its second cluster issuer at boot", func(t *testing.T) {
		newIdentities(t, oidctest.New(t), nil, second)
		testwait.Eventually(t, "the background read of the second issuer to start", func() bool {
			reads = slices.DeleteFunc(goroutinetest.Running(issuerReadFrame), func(id uint64) bool { return slices.Contains(before, id) })
			return len(reads) > 0
		})
	})
	if len(reads) == 0 {
		t.Fatal("no background read of the second issuer was seen running, so none was checked to end")
	}
	for _, id := range reads {
		testwait.Eventually(t, "the background read of the second issuer to end with its test", func() bool { return !goroutinetest.Live(id) })
	}
}

// issuerReadFrame is the frame of the goroutine that reads, in the background, each cluster issuer
// a boot could not read (identity/kubernetes' issuerReads.run).
const issuerReadFrame = "github.com/sjawhar/envoy/internal/oidc.(*IssuerSet).Run("

// pendingRequest asks for TEST_SECRET as the session and answers the pending request and its
// record.
func pendingRequest(t *testing.T, rig *Rig, enrollmentID string, key *ecdsa.PrivateKey) (requestID, recordID string) {
	t.Helper()
	compact, err := record.Sign(key, rig.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "TEST_SECRET", Actions: []string{"inject"}}}, "checking Rig.Decide decides on the broker's page", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := signed(t, rig, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	var created struct {
		RequestID string  `json:"request_id"`
		State     string  `json:"state"`
		RecordID  *string `json:"record_id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests TEST_SECRET = %d %s, want a pending request with a record", status, body)
	}
	return created.RequestID, *created.RecordID
}

// signed sends a request as the session, with its proof.
func signed(t *testing.T, rig *Rig, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, rig.URL+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return rig.Req(t, method, path, map[string]string{"Proof": p}, body)
}
