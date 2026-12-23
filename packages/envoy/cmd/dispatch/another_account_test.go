package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const anotherGoogleSubject = "another-google-account"

func TestAnotherAccountAtAnAddressHoldsItWhileTheEarlierAccessLasts(t *testing.T) {
	t.Parallel()
	const whoami = "/api/v1/whoami"
	const tokens = "/api/v1/me/agent-tokens"
	t.Run("replacement and release", func(t *testing.T) {
		r := newCredentialsRig(t, earlierAccountRigOptions())
		a := r.signIn(rigAda)
		r.mintPersonalToken(a)
		r.mintMachineLogin(a)
		r.mintBrokerToken(a)
		var listed []struct{ ID string }
		if got := r.cookieGet(a, tokens); got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &listed) != nil || len(listed) != 1 || listed[0].ID == "" {
			t.Fatalf("list A's personal token: %s", got)
		}
		tokenPath := tokens + "/" + listed[0].ID
		for name, got := range map[string]credentialAnswer{
			"A's personal token": r.personalTokenGet(a, whoami),
			"A's broker token":   r.brokerTokenGet(a, a.brokerToken, whoami),
		} {
			if got.status != http.StatusOK {
				t.Fatalf("%s before B signs in: %s, want 200", name, got)
			}
		}
		r.dateConfirmationBack(a.email, time.Hour)
		before := anotherAccountMembership(t, r, a.email)
		b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
		signedIn := time.Now()
		r.signInAs(b, b.subject)
		if got := r.personalTokenGet(a, whoami); got.status != http.StatusUnauthorized || got.code != "MEMBERSHIP_HELD" {
			t.Fatalf("A's earlier personal token after B signs in: %s, want 401 MEMBERSHIP_HELD", got)
		}
		held := requireEarlierAccount(t, r, a, b)
		if held.RefreshToken == "" || held.RefreshToken == before.RefreshToken {
			t.Fatal("B's verified callback did not replace A's refresh token")
		}
		var boundSubject string
		if err := r.people.pool.QueryRow(testwait.Context(t), `select subject from browser_principals where email = $1`, b.email).Scan(&boundSubject); err != nil || boundSubject != b.subject {
			t.Fatalf("B's verified callback bound browser subject %q (%v), want %q", boundSubject, err, b.subject)
		}
		if got := r.cookieGet(a, whoami); got.status != http.StatusUnauthorized {
			t.Fatalf("A's old browser session: %s, want 401", got)
		}
		if got := r.cookieGet(b, whoami); got.status != http.StatusOK {
			t.Fatalf("B's new browser session: %s, want 200", got)
		}
		waitForEarlierAccountRefusal(t, signedIn.Add(55*time.Second), "A's broker token at Dispatch", "MEMBERSHIP_HELD", func() credentialAnswer {
			return r.brokerTokenGet(a, a.brokerToken, whoami)
		})
		waitForEarlierAccountRefusal(t, signedIn.Add(55*time.Second), "A's machine login exchange", "membership_held", func() credentialAnswer {
			_, got := r.exchange(a)
			return got
		})
		login := r.client.DeviceLogin(t, ciphertest.NewSigningKey(t), b.email, "pending-machine")
		machineID := pendingEarlierAccountRequest(t, r, b, login.UserCode, false)
		asks := len(r.brokerFront.asks())
		for _, decision := range []struct{ version, state, action string }{
			{"v1", "approved", "approve"}, {"v1", "denied", "deny"}, {"v2", "approved", ""}, {"v2", "denied", ""},
		} {
			path := "/api/" + decision.version + "/credential-requests/" + machineID
			if decision.version == "v1" {
				requireEarlierAccountRefusal(t, b.email, "v1 machine login "+decision.state, r.cookieSend(b, http.MethodPost, path+"/"+decision.action, fmt.Sprintf(`{"code":%q}`, login.UserCode)))
			} else {
				requireEarlierAccountRefusal(t, b.email, "v2 machine login "+decision.state, r.cookieSend(b, http.MethodPut, path+"/state", fmt.Sprintf(`{"code":%q,"state":%q}`, login.UserCode, decision.state)))
			}
		}
		code := earlierAccountDispatchSignInCode(t, r, b.email)
		id := pendingEarlierAccountRequest(t, r, b, code, true)
		requireEarlierAccountRefusal(t, b.email, "B's device sign-in decision",
			r.cookieSend(b, http.MethodPost, "/api/v1/credential-requests/"+id+"/approve", fmt.Sprintf(`{"code":%q,"scopes":["person"]}`, code)))
		for _, ask := range r.brokerFront.asks()[asks:] {
			if ask.method == http.MethodPost && strings.HasPrefix(ask.path, "/v1/credential-requests/") {
				t.Errorf("B's browser decision reached the broker at %s", ask.path)
			}
		}
		requireEarlierAccountRefusal(t, b.email, "B's browser mint", r.cookieSend(b, http.MethodPost, tokens, `{"name":"B's blocked token"}`))
		requireEarlierAccountRefusal(t, b.email, "B's scope change", r.cookieSend(b, http.MethodPatch, tokenPath, `{"scopes":["person","approve","p0"]}`))
		r.signInAs(b, b.subject)
		requireEarlierAccount(t, r, a, b)
		if got := r.cookieSend(b, http.MethodDelete, tokenPath, ""); got.status != http.StatusNoContent {
			t.Fatalf("end A's personal token: %s, want 204", got)
		}
		status, body := r.client.UI(t, http.MethodPost, "/v1/launcher-credentials/"+a.credential+"/revoke-by-approver", map[string]string{"approver": a.email})
		if status != http.StatusOK {
			t.Fatalf("end A's machine login: %d %s, want 200", status, body)
		}
		requireEarlierBrokerAccess(t, r, a.email, earlierBrokerAccess{})
		signedIn = time.Now()
		r.signInAs(b, b.subject)
		released := anotherAccountMembership(t, r, b.email)
		if released.Held || released.HeldEarlierSub != "" || released.Subject != b.subject {
			t.Fatalf("the last earlier access ended, then B signed in: held=%t earlier=%q account=%q", released.Held, released.HeldEarlierSub, released.Subject)
		}
		r.mintPersonalToken(b)
		waitForEarlierAccountRefusal(t, signedIn.Add(40*time.Second), "B's new token", "", func() credentialAnswer { return r.personalTokenGet(b, whoami) })
	})

	for _, tc := range []struct {
		name    string
		options rigOptions
		want    earlierBrokerAccess
		prepare func(*credentialsRig, *rigPerson)
	}{
		{"only a personal token", earlierAccountRigOptions(), earlierBrokerAccess{}, (*credentialsRig).mintPersonalToken},
		{"only a machine login", earlierAccountRigOptions(), earlierBrokerAccess{MachineLogins: 1}, (*credentialsRig).mintMachineLogin},
		{"only a sign-in on a machine", rigOptions{broker: earlierAccountRigOptions().broker, machineSignIn: true}, earlierBrokerAccess{SignIns: 1}, func(r *credentialsRig, a *rigPerson) {
			if got := r.signInOnMachine(a); got.status != http.StatusOK || a.signInCredential == "" {
				r.t.Fatalf("sign in on a machine: %s", got)
			}
		}},
		{"only one exchange entry", rigOptions{broker: []ciphertest.Option{
			ciphertest.WithExchangeListings(ciphertest.ExchangeAccount+"="+ciphertest.ExchangeProject+"="+rigAda, ""),
		}}, earlierBrokerAccess{ExchangeEntries: 1}, nil},
		{"only a pod account mapping", earlierAccountRigOptions(ciphertest.WithPersonPod("system:serviceaccount:example:person", "person-pod", rigAda)), earlierBrokerAccess{PodOperatorMappings: 1}, nil},
		{"broker stopped", earlierAccountRigOptions(), earlierBrokerAccess{}, func(r *credentialsRig, _ *rigPerson) { r.stopBroker(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCredentialsRig(t, tc.options)
			a := r.signIn(rigAda)
			if tc.prepare != nil {
				tc.prepare(r, a)
			}
			requireEarlierBrokerAccess(t, r, a.email, tc.want)
			b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
			r.signInAs(b, b.subject)
			requireEarlierAccount(t, r, a, b)
			r.signInAs(b, b.subject)
			requireEarlierAccount(t, r, a, b)
		})
	}

	t.Run("fallback callback with no principal store", func(t *testing.T) {
		t.Parallel()
		opts := earlierAccountRigOptions()
		opts.withoutPrincipal = true
		r := newCredentialsRig(t, opts)
		a := r.signIn(rigAda)
		r.mintPersonalToken(a)
		b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
		r.signInAs(b, b.subject)
		if got := r.personalTokenGet(a, whoami); got.status != http.StatusUnauthorized || got.code != "MEMBERSHIP_HELD" {
			t.Fatalf("A's earlier personal token after B's fallback callback: %s, want 401 MEMBERSHIP_HELD", got)
		}
		requireEarlierAccount(t, r, a, b)
		if got := r.cookieGet(b, whoami); got.status != http.StatusOK {
			t.Fatalf("B's fallback callback session: %s, want 200", got)
		}
		var bound bool
		if err := r.people.pool.QueryRow(testwait.Context(t), `select exists (select 1 from browser_principals where email = $1)`, b.email).Scan(&bound); err != nil || bound {
			t.Fatalf("fallback callback bound a principal: %t (%v), want no binding", bound, err)
		}
	})

	t.Run("broker does not answer within five seconds", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, earlierAccountRigOptions())
		if r.brokerAccessTimeout != 5*time.Second {
			t.Fatalf("the callback's broker client timeout is %s, want 5s", r.brokerAccessTimeout)
		}
		a := r.signIn(rigAda)
		b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
		canceled := make(chan time.Time, 2)
		note := func() { canceled <- time.Now() }
		r.brokerFront.accessCanceled.Store(&note)
		r.slowBroker(20 * time.Second)
		for range 2 {
			asks := len(r.brokerFront.asks())
			r.signInAs(b, b.subject)
			requireEarlierAccount(t, r, a, b)
			select {
			case at := <-canceled:
				calls := r.brokerFront.asks()[asks:]
				if len(calls) != 1 || calls[0].path != "/v1/person-access" || calls[0].person != a.email || at.Sub(calls[0].at) < 4*time.Second {
					t.Fatalf("broker canceled the wrong or an early request: %+v", calls)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the slow broker did not observe the callback cancel its access request")
			}
		}
	})

	t.Run("the same account releases an ordinary hold without asking the broker", func(t *testing.T) {
		t.Parallel()
		r := newCredentialsRig(t, earlierAccountRigOptions())
		a := r.signIn(rigAda)
		r.google.RefuseRefreshOf(a.email)
		r.dateConfirmationBack(a.email, 2*time.Hour)
		if got := r.cookieGet(a, whoami); got.status != http.StatusUnauthorized {
			t.Fatalf("A's browser after Google refused the refresh: %s, want 401", got)
		}
		before := anotherAccountMembership(t, r, a.email)
		if !before.Held || before.HeldEarlierSub != "" {
			t.Fatalf("Google's refusal: held=%t earlier=%q; want held with no earlier account", before.Held, before.HeldEarlierSub)
		}
		asks := len(r.brokerFront.asks())
		r.signInAs(a, a.subject)
		for _, ask := range r.brokerFront.asks()[asks:] {
			if ask.method == http.MethodGet && ask.path == "/v1/person-access" {
				t.Fatalf("A's own sign-in asked the broker about %s", ask.person)
			}
		}
		after := anotherAccountMembership(t, r, a.email)
		if after.Held || after.HeldEarlierSub != "" || after.Subject != a.subject || after.RefreshToken == "" {
			t.Fatalf("A's own sign-in after the refusal: held=%t earlier=%q account=%q, want A not held with a token", after.Held, after.HeldEarlierSub, after.Subject)
		}
	})
}

type earlierBrokerAccess struct {
	MachineLogins       int `json:"machine_logins"`
	SignIns             int `json:"signins"`
	ExchangeEntries     int `json:"exchange_entries"`
	PodOperatorMappings int `json:"pod_operator_mappings"`
}

func requireEarlierBrokerAccess(t *testing.T, r *credentialsRig, email string, want earlierBrokerAccess) {
	t.Helper()
	status, body := r.client.UI(t, http.MethodGet, "/v1/person-access?person="+email, nil)
	var got earlierBrokerAccess
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil || got != want {
		t.Fatalf("broker access for %s: %d %s; want %+v", email, status, body, want)
	}
}

func earlierAccountRigOptions(options ...ciphertest.Option) rigOptions {
	return rigOptions{broker: append([]ciphertest.Option{ciphertest.WithExchangeListings("", "")}, options...)}
}

func anotherAccountMembership(t *testing.T, r *credentialsRig, email string) auth.PersonMembership {
	t.Helper()
	got, found, err := r.people.Membership(testwait.Context(t), email)
	if err != nil || !found {
		t.Fatalf("read %s's people row: found=%t, %v", email, found, err)
	}
	return got
}

func requireEarlierAccount(t *testing.T, r *credentialsRig, a, b *rigPerson) auth.PersonMembership {
	t.Helper()
	got := anotherAccountMembership(t, r, a.email)
	if !got.Held || got.HeldEarlierSub != a.subject || got.Subject != b.subject {
		t.Fatalf("B's sign-in: held=%t earlier=%q account=%q, want held for %q and signed in as %q", got.Held, got.HeldEarlierSub, got.Subject, a.subject, b.subject)
	}
	return got
}

func requireEarlierAccountRefusal(t *testing.T, email, name string, got credentialAnswer) {
	t.Helper()
	if got.status == http.StatusCreated {
		t.Errorf("%s: 201, want 401 MEMBERSHIP_HELD; a new credential was issued", name)
		return
	}
	if got.status != http.StatusUnauthorized || got.code != "MEMBERSHIP_HELD" || !strings.Contains(got.body, email) || !strings.Contains(got.body, "earlier account") {
		t.Errorf("%s: %d %s, want 401 MEMBERSHIP_HELD naming the earlier account's access at %s", name, got.status, got.body, email)
	}
}

func waitForEarlierAccountRefusal(t *testing.T, deadline time.Time, name, code string, read func() credentialAnswer) {
	t.Helper()
	var got credentialAnswer
	var next time.Time
	testwait.Until(t, name+" to answer with the expected membership result", func() (credentialAnswer, bool) {
		now := time.Now()
		if now.After(deadline) {
			t.Fatalf("%s after the bound: %s, want %q before the bound", name, got, code)
		}
		if now.Before(next) {
			return got, false
		}
		got = read()
		now = time.Now()
		if now.After(deadline) {
			t.Fatalf("%s after the bound: %s, want %q before the bound", name, got, code)
		}
		next = now.Add(time.Second)
		if got.code != code || code == "" && got.status != http.StatusOK {
			return got, false
		}
		if code == "MEMBERSHIP_HELD" && got.status != http.StatusUnauthorized {
			t.Fatalf("%s: %s, want 401 MEMBERSHIP_HELD", name, got)
		}
		return got, true
	})
}

func pendingEarlierAccountRequest(t *testing.T, r *credentialsRig, b *rigPerson, code string, dispatchSignIn bool) string {
	t.Helper()
	var record struct {
		RecordID       string    `json:"record_id"`
		State          string    `json:"state"`
		DispatchScopes *[]string `json:"dispatch_scopes"`
	}
	got := r.cookieSend(b, http.MethodPost, "/api/v1/credential-requests/machine-lookup", fmt.Sprintf(`{"code":%q}`, code))
	if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &record) != nil || record.RecordID == "" || record.State != "pending" || (record.DispatchScopes != nil) != dispatchSignIn {
		t.Fatalf("look up pending request (Dispatch sign-in=%t): %d %s", dispatchSignIn, got.status, got.body)
	}
	return record.RecordID
}

func earlierAccountDispatchSignInCode(t *testing.T, r *credentialsRig, email string) string {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := record.Sign(key, r.broker.URL, []record.AuthorizationDetail{{
		Type: "launcher_credential", Identifier: "device-sign-in", Actions: []string{oauthwire.ScopePerson},
	}}, "Dispatch sign-in", email, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	config := oauth2.Config{
		ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.ScopeDispatch},
		Endpoint: oauth2.Endpoint{DeviceAuthURL: r.broker.URL + "/v1/oauth/device_authorization", AuthStyle: oauth2.AuthStyleInParams},
	}
	ctx := context.WithValue(testwait.Context(t), oauth2.HTTPClient, &http.Client{
		Transport: cipherclient.NewDPoPTransport(key, r.transport), Timeout: 20 * time.Second,
	})
	grant, err := config.DeviceAuth(ctx, oauth2.SetAuthURLParam("request", signed), oauth2.SetAuthURLParam("dpop_jkt", jkt))
	if err != nil {
		t.Fatalf("request a Dispatch sign-in device code: %v", err)
	}
	return grant.UserCode
}

func TestAMintAndAnotherAccountsSignInToTheAddressAreOrdered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, trigger, firstQuery, secondQuery string
		mintFirst                              bool
	}{
		{"mint locks first", `create trigger pause_mint before insert on agent_tokens
			for each row execute function pause_earlier_account_write()`, "insert into agent_tokens %", "select coalesce(sub, '')%for update", true},
		{"sign-in locks first", `create trigger pause_sign_in before update of sub on people
			for each row when (old.sub is distinct from new.sub) execute function pause_earlier_account_write()`, "%update people%set signed_in_at%", "select %from people where email = $1 for share", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredentialsRig(t, earlierAccountRigOptions())
			a := r.signIn(rigAda)
			b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
			var callback *http.Request
			codeFlowSignIn(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/auth/callback" {
					callback = req
					return
				}
				r.handler.ServeHTTP(w, req)
			}), r.google, map[string]any{"sub": b.subject, "email": a.email, "email_verified": true, "hd": "example.com"})
			if callback == nil {
				t.Fatal("did not prepare B's verified callback")
			}
			mint := httptest.NewRequest(http.MethodPost, rigOrigin+"/api/v1/me/agent-tokens", strings.NewReader(`{"name":"A's concurrent mint"}`))
			mint.AddCookie(a.cookie)
			mint.Header.Set("Origin", rigOrigin)
			mint.Header.Set("Content-Type", "application/json")
			ctx := testwait.Context(t)
			pool := r.people.pool
			pause := pauseEarlierAccountWrite(t, pool, tc.trigger)
			defer pause.Rollback(ctx)
			first, second := mint, callback
			if !tc.mintFirst {
				first, second = callback, mint
			}
			start := func(req *http.Request) <-chan credentialAnswer {
				answered := make(chan credentialAnswer, 1)
				go func() { answered <- r.serve(req.WithContext(ctx)) }()
				return answered
			}
			firstAnswer := start(first)
			firstPID, early, answered := earlierAccountLockWait(t, pool, pause.Conn().PgConn().PID(), tc.firstQuery, firstAnswer)
			if answered {
				t.Fatalf("the first write returned before its transaction paused: %d %s", early.status, early.code)
			}
			secondAnswer := start(second)
			_, early, answered = earlierAccountLockWait(t, pool, firstPID, tc.secondQuery, secondAnswer)
			if answered {
				row := anotherAccountMembership(t, r, a.email)
				t.Fatalf("the second write bypassed the first write's lock: %d %s; B's sign-in held=%t", early.status, early.code, row.Held)
			}
			if err := pause.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			firstResult := testwait.Receive(t, "first write to finish", firstAnswer)
			secondResult := testwait.Receive(t, "second write to finish", secondAnswer)
			if tc.mintFirst {
				if firstResult.status != http.StatusCreated || secondResult.status != http.StatusFound {
					t.Fatalf("A's mint then B's sign-in = %d, %d; want 201, 302", firstResult.status, secondResult.status)
				}
				requireEarlierAccount(t, r, a, b)
			} else {
				if firstResult.status != http.StatusFound || secondResult.status != http.StatusUnauthorized || secondResult.code != "NO_IDENTITY" {
					t.Fatalf("B's sign-in then A's mint = %d, %d %s; want 302, 401 NO_IDENTITY", firstResult.status, secondResult.status, secondResult.code)
				}
				row := anotherAccountMembership(t, r, a.email)
				if row.Held || row.Subject != b.subject {
					t.Fatalf("B signed in without any earlier access: held=%t account=%q; want B not held", row.Held, row.Subject)
				}
			}
		})
	}
}

// The first write's trigger queues on the test transaction's advisory lock after the
// production code has taken its people-row lock. A second request must queue behind
// that same backend, not merely be slow to complete.
func pauseEarlierAccountWrite(t *testing.T, pool *store.Pool, trigger string) pgx.Tx {
	t.Helper()
	ctx := testwait.Context(t)
	for _, sql := range []string{`create function pause_earlier_account_write() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(9164143); return new; end
		$$`, trigger} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(9164143)"); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	return tx
}

func earlierAccountLockWait(t *testing.T, pool *store.Pool, blocker uint32, query string, response <-chan credentialAnswer) (uint32, credentialAnswer, bool) {
	t.Helper()
	type result struct {
		pid      uint32
		response credentialAnswer
		answered bool
	}
	ctx := testwait.Context(t)
	got := testwait.Until(t, "request to queue at "+query+" or answer", func() (result, bool) {
		select {
		case early := <-response:
			return result{response: early, answered: true}, true
		default:
		}
		var pid uint32
		if err := pool.QueryRow(ctx, `select coalesce((
			select pid from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
			and query like $1 and $2 = any(pg_blocking_pids(pid))
		), 0)`, query, int32(blocker)).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return result{pid: pid}, pid != 0
	})
	return got.pid, got.response, got.answered
}
