package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const servedBob = "bob@example.com"

const heldWords = "Sign in to Dispatch again to end the hold."
const uncheckableWords = "sign-in service"

const refusedAccount = "Dispatch refused the broker's own account token"

type brokerAccount struct {
	bearer  string
	refused atomic.Bool
}

func (a *brokerAccount) Read() (string, error) {
	if a.refused.Load() {
		return "a bearer Dispatch does not take", nil
	}
	return a.bearer, nil
}

type holdDispatch struct {
	standIn *projectaccesstest.Server
	account *brokerAccount
	access  *projectaccess.Client
	gate    *hold.Gate
	store   *store.Store
	ahead   atomic.Int64
}

func newHoldDispatch(t *testing.T, rows map[string]projectaccesstest.Row, people ...string) *holdDispatch {
	t.Helper()
	kinds := map[string]string{}
	for _, p := range people {
		kinds[p] = projectaccess.MemberFull
	}
	d := &holdDispatch{standIn: projectaccesstest.NewServer(t, rows, kinds)}
	d.account = &brokerAccount{bearer: d.standIn.Token}
	d.access = projectaccess.New(d.standIn.URL, d.account, nil)
	d.access.UseClock(d.now)
	d.store = storetest.Open(t)
	d.access.Keep(d.store, nil, nil)
	d.gate = hold.New(d.standIn.HoldSource)
	return d
}

func (d *holdDispatch) now() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) }

func (d *holdDispatch) configure(c *oauth.Config) {
	c.Exchange.Projects, c.Exchange.Hold = d.access, d.gate
	c.Exchange.Member = projectaccess.Members(d.access, []string{signInDomain})
}

func (d *holdDispatch) pastCache() { d.ahead.Add(int64(projectaccess.CacheTTL + time.Second)) }

func (d *holdDispatch) hold(person string) { d.standIn.SetHeld(person, true) }

func (d *holdDispatch) refuseAccount() {
	d.account.refused.Store(true)
	d.pastCache()
}

func expectTrade(t *testing.T, what string, status int, body map[string]any, wantStatus int, code, says string) {
	t.Helper()
	description, _ := body["error_description"].(string)
	switch {
	case wantStatus == http.StatusOK && (status != http.StatusOK || body["access_token"] == nil):
		t.Errorf("%s = %d %v %q, want 200 and an access token", what, status, body["error"], description)
	case wantStatus != http.StatusOK && (status != wantStatus || body["error"] != code || body["access_token"] != nil || !strings.Contains(description, says)):
		t.Errorf("%s = %d %v %q, want %d %s with no access token, saying %q", what, status, body["error"], description, wantStatus, code, says)
	}
}

func expectNothingMinted(t *testing.T, f *exchangeFixture, what string, before int) {
	t.Helper()
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Errorf("%s left %d access tokens, want the %d before it: a refused trade mints nothing", what, after, before)
	}
}

// If this test fails because it is brittle, delete it.
func TestHeldMachineLoginTokenExchangeIsRefused(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	f := newExchangeFixture(t, d.configure)
	adaKey, bobKey, endedKey := newKey(t), newKey(t), newKey(t)
	adaToken := f.devBoxToken(t, adaKey, person)
	bobToken := f.devBoxToken(t, bobKey, servedBob)
	ended := f.newCredential(t)
	endedToken := f.devBoxTokenOf(t, endedKey, person, ended)
	trade := func(token, session string, key *ecdsa.PrivateKey) (int, map[string]any) {
		t.Helper()
		return f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, session), key)
	}
	d.hold(person)

	before := f.count(t, "oauth_access_tokens")
	status, body := trade(adaToken, "ada-devbox", adaKey)
	expectTrade(t, "ada's machine token trade while she is held", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords)
	expectNothingMinted(t, f, "ada's refused trade", before)
	if _, err := f.pool.Exec(context.Background(), `update launcher_credentials set revoked_at = now() where id = $1`, ended); err != nil {
		t.Fatalf("revoke ada's second machine login: %v", err)
	}
	status, body = trade(endedToken, "ada-ended-devbox", endedKey)
	expectTrade(t, "the trade of ada's ended machine login while she is held", status, body, http.StatusBadRequest, "invalid_grant",
		"The machine login the subject token belongs to has ended.")
	status, body = trade(bobToken, "bob-devbox", bobKey)
	expectTrade(t, "bob's machine token trade", status, body, http.StatusOK, "", "")

	d.standIn.SetHoldUncheckable(true)
	before = f.count(t, "oauth_access_tokens")
	status, body = trade(adaToken, "ada-devbox", adaKey)
	expectTrade(t, "ada's machine token trade when the hold cannot be checked", status, body, http.StatusInternalServerError, "server_error", uncheckableWords)
	expectNothingMinted(t, f, "ada's uncheckable trade", before)

	d.standIn.SetHoldUncheckable(false)
	d.standIn.SetHeld(person, false)
	d.refuseAccount()
	status, body = trade(adaToken, "ada-devbox", adaKey)
	expectTrade(t, "ada's machine token trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = trade(bobToken, "bob-devbox", bobKey)
	expectTrade(t, "bob's machine token trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
}

// If this test fails because it is brittle, delete it.
func TestHeldPersonSignInTradeIsRefused(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	f := newSignInFixtureWith(t, d.configure)
	trade := func(login, session string, key *ecdsa.PrivateKey, member bool) (int, map[string]any) {
		t.Helper()
		form := signInForm(
			f.personToken(t, login, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true),
			session)
		if member {
			form.Set(oauthwire.FormMember, "true")
		}
		return f.exchange(t, form, key)
	}
	adaKey, bobKey, revokedKey := newKey(t), newKey(t), newKey(t)
	f.revoke(t, revokedKey)
	d.hold(person)

	before := f.count(t, "oauth_access_tokens")
	status, body := trade(person, "ada-box-1", adaKey, false)
	expectTrade(t, "ada's sign-in trade while she is held", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords)
	expectNothingMinted(t, f.exchangeFixture, "ada's refused sign-in trade", before)
	status, body = trade(person, "ada-box-2", revokedKey, false)
	expectTrade(t, "ada's sign-in trade of a revoked box key while she is held", status, body, http.StatusBadRequest, "invalid_grant", "agent-secrets login")
	status, body = trade(servedBob, "bob-box-1", bobKey, false)
	expectTrade(t, "bob's sign-in trade", status, body, http.StatusOK, "", "")

	d.standIn.SetHoldUncheckable(true)
	before = f.count(t, "oauth_access_tokens")
	status, body = trade(person, "ada-box-1", adaKey, false)
	expectTrade(t, "ada's sign-in trade when the hold cannot be checked", status, body, http.StatusInternalServerError, "server_error", uncheckableWords)
	expectNothingMinted(t, f.exchangeFixture, "ada's uncheckable sign-in trade", before)

	d.standIn.SetHoldUncheckable(false)
	d.standIn.SetHeld(person, false)
	d.refuseAccount()
	status, body = trade(person, "ada-box-1", adaKey, true)
	expectTrade(t, "ada's sign-in asking for her member kind while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = trade(servedBob, "bob-box-1", bobKey, true)
	expectTrade(t, "bob's sign-in asking for his member kind while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
}

// If this test fails because it is brittle, delete it.
func TestHeldExchangeEntryIsRefused(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project:      {Visibility: "private", Owner: person},
		otherProject: {Visibility: "private", Owner: otherPerson},
	}, person, otherPerson)
	f := newExchangeFixture(t, d.configure)
	adaKey, otherKey, readKey := newKey(t), newKey(t), newKey(t)
	f.registers(t, otherAccount, "pod-uid-other", "other-session")
	adaPod := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-ada"), oauthwire.SubjectTokenTypeKubernetes, daemonSession)
	otherPod := exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, "other-session")
	readPod := f.readPodForm(t)
	d.hold(person)

	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, adaPod, adaKey)
	expectTrade(t, "the trade of a pod whose entry names ada while she is held", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords)
	expectNothingMinted(t, f, "the refused pod's trade", before)
	status, body = f.exchange(t, otherPod, otherKey)
	expectTrade(t, "the trade of a pod whose entry names "+otherPerson, status, body, http.StatusOK, "", "")
	status, body = f.exchange(t, readPod, readKey)
	expectTrade(t, "the trade of a pod whose entry names no person", status, body, http.StatusOK, "", "")

	d.standIn.SetHoldUncheckable(true)
	before = f.count(t, "oauth_access_tokens")
	status, body = f.exchange(t, adaPod, adaKey)
	expectTrade(t, "the trade of ada's pod when the hold cannot be checked", status, body, http.StatusInternalServerError, "server_error", uncheckableWords)
	expectNothingMinted(t, f, "the pod's uncheckable trade", before)
	status, body = f.exchange(t, readPod, readKey)
	expectTrade(t, "the trade of a personless pod when holds cannot be checked", status, body, http.StatusOK, "", "")

	d.standIn.SetHoldUncheckable(false)
	d.standIn.SetHeld(person, false)
	d.refuseAccount()
	status, body = f.exchange(t, adaPod, adaKey)
	expectTrade(t, "the trade of ada's pod while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = f.exchange(t, readPod, readKey)
	expectTrade(t, "the trade of a pod whose entry names no person, while Dispatch refuses the broker's account", status, body, http.StatusOK, "", "")
}
