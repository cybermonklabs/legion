package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

const servedBob = "bob@example.com"

func heldWords(person string) string {
	return person + "'s credentials are held by Dispatch; they work again when " + person +
		" signs in to Dispatch, or when Dispatch can confirm " + person + " with Google again"
}

func unkeptWords(person string) string {
	return "whether Dispatch holds " + person + " cannot be read: the broker could not keep Dispatch's answer that holds them"
}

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
	st, err := store.Open(context.Background(), storetest.URL(t))
	if err != nil {
		t.Fatalf("open the gate's store: %v", err)
	}
	t.Cleanup(st.Close)
	d.store = st
	d.access.Keep(st, nil, nil)
	d.gate = hold.New(hold.Config{Access: d.access, Now: d.now})
	return d
}

func (d *holdDispatch) now() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) }

func (d *holdDispatch) configure(c *oauth.Config) {
	c.Exchange.Projects, c.Exchange.Hold = d.access, d.gate
}

func (d *holdDispatch) pastCache() { d.ahead.Add(int64(projectaccess.CacheTTL + time.Second)) }

func (d *holdDispatch) hold(person string) {
	d.standIn.SetHeld(person, true)
	d.pastCache()
}

func (d *holdDispatch) loseStore() {
	d.store.Close()
	d.pastCache()
}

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
	expectTrade(t, "ada's machine token trade while Dispatch holds her", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(person))
	expectNothingMinted(t, f, "ada's refused trade", before)
	if _, err := f.pool.Exec(context.Background(), `update launcher_credentials set revoked_at = now() where id = $1`, ended); err != nil {
		t.Fatalf("revoke ada's second machine login: %v", err)
	}
	status, body = trade(endedToken, "ada-ended-devbox", endedKey)
	expectTrade(t, "the trade of ada's ended machine login while Dispatch holds her", status, body, http.StatusBadRequest, "invalid_grant",
		"The machine login the subject token belongs to has ended.")
	status, body = trade(bobToken, "bob-devbox", bobKey)
	expectTrade(t, "bob's machine token trade", status, body, http.StatusOK, "", "")

	d.loseStore()
	status, body = trade(adaToken, "ada-devbox", adaKey)
	expectTrade(t, "ada's machine token trade while the broker can keep no answer", status, body, http.StatusInternalServerError, "server_error", unkeptWords(person))
	status, body = trade(bobToken, "bob-devbox", bobKey)
	expectTrade(t, "bob's machine token trade while the broker can keep no answer", status, body, http.StatusOK, "", "")

	d.refuseAccount()
	status, body = trade(adaToken, "ada-devbox", adaKey)
	expectTrade(t, "ada's machine token trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = trade(bobToken, "bob-devbox", bobKey)
	expectTrade(t, "bob's machine token trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
}

type bodyAtHoldCutoff struct {
	io.Reader
	beforeRead func()
}

func (b *bodyAtHoldCutoff) Read(p []byte) (int, error) {
	if b.beforeRead != nil {
		f := b.beforeRead
		b.beforeRead = nil
		f()
	}
	return b.Reader.Read(p)
}

type tradeDeadline struct {
	context.Context
	at time.Time
}

func (d tradeDeadline) Deadline() (time.Time, bool) { return d.at, true }

func TestAnExchangeCannotUseASavedAnswerWhenItsBodyUsedTheAskBudget(t *testing.T) {
	for _, row := range []struct {
		name   string
		outage bool
	}{
		{"healthy Dispatch must be asked", false},
		{"a witnessed outage can still use the saved answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			refresh := time.Now()
			fake := clocktest.New(refresh.Add(10*time.Second + 500*time.Millisecond))
			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "public", Owner: person}}, person)
			d.access.UseClock(fake.Now)
			d.gate = hold.New(hold.Config{Access: d.access, Clock: fake, Now: fake.Now})
			f := newExchangeFixture(t, d.configure)
			key := newKey(t)
			// Unlike a machine-login trade, a fixed pod entry does not ask the
			// person route for an approver's member kind before checking the hold.
			form := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-slow-body"), oauthwire.SubjectTokenTypeKubernetes, daemonSession)
			if row.outage {
				form = exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "slow-body-outage")
			}
			ctx, cancel := fake.WithDeadline(t.Context(), refresh.Add(55*time.Second+500*time.Millisecond))
			ctx = tradeDeadline{Context: ctx, at: refresh.Add(55*time.Second + 500*time.Millisecond)}
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, f.url+"/token", &bodyAtHoldCutoff{
				Reader: strings.NewReader(form.Encode()),
				beforeRead: func() {
					// The last question answered before the hold was recorded just before R+15s.
					fake.Set(refresh.Add(15*time.Second - time.Millisecond))
					if got := d.gate.Decide(t.Context(), person); got.Kind != hold.Served {
						t.Fatalf("warm the saved answer: %+v", got)
					}
					fake.Set(refresh.Add(15 * time.Second))
					d.standIn.SetHeld(person, true)
					fake.Set(refresh.Add(55*time.Second + 100*time.Millisecond))
					if row.outage {
						d.standIn.SetDown(true)
						if _, err := d.access.Person(t.Context(), person); err == nil {
							t.Fatal("the attempted current read did not see the outage")
						}
					}
				},
			})
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("DPoP", dpopProof(t, key, f.url+"/token"))
			before := f.count(t, "oauth_access_tokens")
			response := httptest.NewRecorder()
			f.provider.Token(response, req, oauth.TokenHooks{})
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if row.outage {
				if response.Code != http.StatusOK {
					t.Fatalf("a witnessed outage gave %d %s with the saved not-held answer, want 200", response.Code, body.Error)
				}
				return
			}
			if response.Code != http.StatusServiceUnavailable || body.Error != "temporarily_unavailable" {
				t.Fatalf("an exchange whose body arrived at R+55.1s answered %d %q; want 503 temporarily_unavailable, not admission without a current hold check", response.Code, body.Error)
			}
			expectNothingMinted(t, f, "the request without enough ask time", before)
			status, held := f.exchange(t, form, key)
			expectTrade(t, "the retry with time for the hold check", status, held, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(person))
		})
	}
}

// TestHeldPersonSignInTradeIsRefused: a person's sign-in trade is refused membership_held while
// Dispatch holds them, minting nothing; a box key the person revoked gets its own refusal first;
// bob's trade is served. While the gate can keep no answer the held person's trade is
// server_error and bob's is served; while Dispatch refuses the broker's own account every trade
// is server_error, though a sign-in naming no project asks Dispatch nothing else.
func TestHeldPersonSignInTradeIsRefused(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	f := newSignInFixtureWith(t, d.configure)
	trade := func(login, session string, key *ecdsa.PrivateKey) (int, map[string]any) {
		t.Helper()
		return f.exchange(t, signInForm(
			f.personToken(t, login, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true),
			session), key)
	}
	adaKey, bobKey, revokedKey := newKey(t), newKey(t), newKey(t)
	f.revoke(t, revokedKey)
	d.hold(person)

	before := f.count(t, "oauth_access_tokens")
	status, body := trade(person, "ada-box-1", adaKey)
	expectTrade(t, "ada's sign-in trade while Dispatch holds her", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(person))
	expectNothingMinted(t, f.exchangeFixture, "ada's refused sign-in trade", before)
	status, body = trade(person, "ada-box-2", revokedKey)
	expectTrade(t, "ada's sign-in trade of a box key she revoked, while Dispatch holds her", status, body, http.StatusBadRequest, "invalid_grant", "agent-secrets login")
	status, body = trade(servedBob, "bob-box-1", bobKey)
	expectTrade(t, "bob's sign-in trade", status, body, http.StatusOK, "", "")

	d.loseStore()
	status, body = trade(person, "ada-box-1", adaKey)
	expectTrade(t, "ada's sign-in trade while the broker can keep no answer", status, body, http.StatusInternalServerError, "server_error", unkeptWords(person))
	status, body = trade(servedBob, "bob-box-1", bobKey)
	expectTrade(t, "bob's sign-in trade while the broker can keep no answer", status, body, http.StatusOK, "", "")

	d.refuseAccount()
	status, body = trade(person, "ada-box-1", adaKey)
	expectTrade(t, "ada's sign-in trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = trade(servedBob, "bob-box-1", bobKey)
	expectTrade(t, "bob's sign-in trade while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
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
	expectTrade(t, "the trade of a pod whose entry names ada, while Dispatch holds her", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(person))
	expectNothingMinted(t, f, "the refused pod's trade", before)
	status, body = f.exchange(t, otherPod, otherKey)
	expectTrade(t, "the trade of a pod whose entry names "+otherPerson, status, body, http.StatusOK, "", "")
	status, body = f.exchange(t, readPod, readKey)
	expectTrade(t, "the trade of a pod whose entry names no person", status, body, http.StatusOK, "", "")

	d.loseStore()
	status, body = f.exchange(t, adaPod, adaKey)
	expectTrade(t, "the trade of ada's pod while the broker can keep no answer", status, body, http.StatusInternalServerError, "server_error", unkeptWords(person))
	status, body = f.exchange(t, otherPod, otherKey)
	expectTrade(t, "the trade of "+otherPerson+"'s pod while the broker can keep no answer", status, body, http.StatusOK, "", "")

	d.refuseAccount()
	status, body = f.exchange(t, adaPod, adaKey)
	expectTrade(t, "the trade of ada's pod while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = f.exchange(t, readPod, readKey)
	expectTrade(t, "the trade of a pod whose entry names no person, while Dispatch refuses the broker's account", status, body, http.StatusOK, "", "")
}
