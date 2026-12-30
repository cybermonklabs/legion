package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const serviceEnded = "The operator has ended the pod or the account that this trade comes from"

func (f *signInFixture) googleTokenAt(t *testing.T, times map[string]any) string {
	t.Helper()
	claims := map[string]any{"iss": f.issuer, "sub": "110" + pinnedMachine, "aud": machineAudience, "email": pinnedMachine, "email_verified": true}
	maps.Copy(claims, times)
	return f.googleIssuer.Mint(t, f.googleKey, claims)
}

func newMachinesFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(*oauth.Config) {}, listing(
		[]kubernetes.AccountEntry{{Account: daemonAccount, Project: project, Person: person, Session: daemonSession}}, nil,
		google.GoogleEntry{Account: pinnedMachine, Service: pinnedFleet, Project: project, Person: person, Session: "pinned-box"},
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Project: project, Person: person, Session: "fleet-box"}))
}

func TestGoogleTokensLiveAtMostAnHour(t *testing.T) {
	t.Parallel()
	f := newMachinesFixture(t)
	at := func(issued, expires time.Duration) map[string]any {
		now := time.Now()
		return map[string]any{"iat": now.Add(issued).Unix(), "exp": now.Add(expires).Unix()}
	}
	without := func(claim string) map[string]any {
		times := at(-time.Minute, 30*time.Minute)
		delete(times, claim)
		return times
	}
	for name, c := range map[string]struct {
		times map[string]any
		taken bool
	}{
		"of an hour, made now":                        {at(0, time.Hour), true},
		"of an hour, near its end":                    {at(-59*time.Minute, time.Minute), true},
		"of an hour and the clocks' tolerance":        {at(-10*time.Minute, 51*time.Minute), true},
		"of more than an hour and the tolerance":      {at(-10*time.Minute, 52*time.Minute), false},
		"of 95 minutes, in the last hour of its life": {at(-40*time.Minute, 55*time.Minute), false},
		"made in the future":                          {at(5*time.Minute, 50*time.Minute), false},
		"with no issue time":                          {without("iat"), false},
		"with no expiry":                              {without("exp"), false},
		"with an issue time that does not read":       {map[string]any{"iat": "soon", "exp": time.Now().Add(time.Hour).Unix()}, false},
	} {
		token := f.googleTokenAt(t, c.times)
		want := http.StatusBadRequest
		if c.taken {
			want = http.StatusOK
		}
		if status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeGoogle, ""), newKey(t)); status != want {
			t.Errorf("the trade of a Google token %s = %d %v, want %d", name, status, body, want)
		}
		signIn := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), token, "ada-box")
		if status, body := f.exchange(t, signIn, newKey(t)); status != want {
			t.Errorf("a person's sign-in beside a machine's Google token %s = %d %v, want %d", name, status, body, want)
		}
		claims, origin, err := f.provider.VerifyMachineToken(t.Context(), oauthwire.SubjectTokenTypeGoogle, token)
		if (err == nil) != c.taken {
			t.Errorf("a pane call with a Google token %s = %v, want it taken: %t", name, err, c.taken)
		}
		if issued, _ := c.times["iat"].(int64); err == nil && (claims.Principal != google.Principal(pinnedMachine) || origin.Account != pinnedMachine || origin.Issued.Unix() != issued) {
			t.Errorf("a pane call with a Google token %s comes from %+v as %q, want %s with the token's own issue time", name, origin, claims.Principal, pinnedMachine)
		}
	}

	day := f.podToken(t, "a-pod", func(claims map[string]any) {
		claims["sub"] = daemonAccount
		maps.Copy(claims, at(-time.Hour, 23*time.Hour))
	})
	f.exchanged(t, exchangeForm(day, oauthwire.SubjectTokenTypeKubernetes, ""), newKey(t))
	if _, origin, err := f.provider.VerifyMachineToken(t.Context(), oauthwire.SubjectTokenTypeKubernetes, day); err != nil || origin.Pod != "a-pod" {
		t.Errorf("a pane call with a Kubernetes token of a day = %+v, %v, want it taken as the pod's", origin, err)
	}
}

func TestATokenOfNoPodAndNoAccountTradesNothing(t *testing.T) {
	t.Parallel()
	f := newMachinesFixture(t)
	unbound := f.podToken(t, "", func(claims map[string]any) {
		claims["sub"] = daemonAccount
		delete(claims, "kubernetes.io")
	})
	for name, token := range map[string]string{"no pod": unbound, "an empty pod": f.podTokenOf(t, daemonAccount, "")} {
		status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, ""), newKey(t))
		if description, _ := body["error_description"].(string); status != http.StatusBadRequest || !strings.Contains(description, "bound to no pod") {
			t.Errorf("the trade of a Kubernetes token that names %s = %d %v, want 400 for a token that is bound to no pod", name, status, body)
		}
		if _, _, err := f.provider.VerifyMachineToken(t.Context(), oauthwire.SubjectTokenTypeKubernetes, token); err == nil {
			t.Errorf("a pane call with a Kubernetes token that names %s was taken", name)
		}
	}
	if stored := f.count(t, "oauth_access_tokens"); stored != 0 {
		t.Errorf("the refused trades stored %d tokens, want none", stored)
	}
}

func TestAPaneCallOfAnEndedMachineIsRefused(t *testing.T) {
	t.Parallel()
	f := newMachinesFixture(t)
	cutoff := time.Now().Add(-5 * time.Minute)
	f.ends(t, serviceends.End{Kind: serviceends.KindAccount, Record: pinnedMachine, At: cutoff})
	f.ends(t, serviceends.End{Kind: serviceends.KindPod, Record: "ended-pod"})
	at := func(issued time.Time) string {
		return f.googleTokenAt(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(time.Hour).Unix()})
	}
	for name, c := range map[string]struct {
		tokenType, token string
		ended            bool
	}{
		"the ended pod":                    {oauthwire.SubjectTokenTypeKubernetes, f.podTokenOf(t, daemonAccount, "ended-pod"), true},
		"another pod":                      {oauthwire.SubjectTokenTypeKubernetes, f.podTokenOf(t, daemonAccount, "other-pod"), false},
		"the ended account before its end": {oauthwire.SubjectTokenTypeGoogle, at(cutoff.Add(-time.Second)), true},
		"the ended account after its end":  {oauthwire.SubjectTokenTypeGoogle, at(cutoff.Add(2 * time.Second)), false},
		"another account":                  {oauthwire.SubjectTokenTypeGoogle, f.machineToken(t, signInMachine, machineAudience, true), false},
	} {
		if _, _, err := f.provider.VerifyMachineToken(t.Context(), c.tokenType, c.token); c.ended != errors.Is(err, serviceends.ErrEnded) || !c.ended && err != nil {
			t.Errorf("a pane call of %s = %v, want it refused as ended: %t", name, err, c.ended)
		}
	}
}

func (f *fixture) ends(t *testing.T, end serviceends.End) {
	t.Helper()
	end.Reason, end.By = "a test ends it", "operator@example.com"
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, end)
		return err
	}); err != nil {
		t.Fatalf("store the end of %s: %v", end.Record, err)
	}
}

func TestNoRightEscapesAnEnd(t *testing.T) {
	t.Parallel()
	const tradingPod = "trading-pod"
	pod, machine := serviceends.End{Kind: serviceends.KindPod, Record: tradingPod}, serviceends.End{Kind: serviceends.KindAccount, Record: signInMachine}
	trades := map[string]struct {
		end    serviceends.End
		table  string
		form   func(t *testing.T, f *signInFixture) url.Values
		goesOn bool
	}{
		"a pods trade": {end: pod, table: "oauth_access_tokens", form: func(t *testing.T, f *signInFixture) url.Values {
			f.registers(t, account, tradingPod, "implementer-g1")
			return exchangeForm(f.podToken(t, tradingPod, nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		}},
		"a pods trade for reading": {end: pod, table: "oauth_narrowed_access_tokens", form: func(t *testing.T, f *signInFixture) url.Values {
			f.registers(t, account, tradingPod, "implementer-g1")
			form := exchangeForm(f.podToken(t, tradingPod, nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
			form.Set("scope", oauthwire.ScopeRead)
			return form
		}},
		"a machines trade": {end: machine, table: "oauth_access_tokens", form: func(t *testing.T, f *signInFixture) url.Values {
			return exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "example-box")
		}},
		"a persons sign-in on the machine": {end: machine, table: "oauth_access_tokens", goesOn: true, form: func(t *testing.T, f *signInFixture) url.Values {
			return f.personTrade(t, "ada-box")
		}},
	}
	count := func(t *testing.T, f *signInFixture) int {
		return f.count(t, "oauth_access_tokens") + f.count(t, "oauth_narrowed_access_tokens")
	}
	for name, trade := range trades {
		t.Run("the end waits for "+name, func(t *testing.T) {
			t.Parallel()
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			form := trade.form(t, f)
			holder := f.holds(t)
			if _, err := holder.Exec(t.Context(), `lock table `+trade.table+` in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			traded := f.sends(t, "/token", form, newKey(t))
			f.awaitsBehind(t, holder, 1, "the trade", traded)
			end := trade.end
			end.Reason, end.By = "a test ends it", "operator@example.com"
			ended := make(chan sentAnswer, 1)
			ctx := testwait.Context(t)
			go func() {
				ended <- sentAnswer{err: pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
					_, err := serviceends.StoreEnd(ctx, tx, end)
					return err
				})}
			}()
			f.awaitsBehind(t, holder, 2, "the end", ended)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the trade that came before the end", traded)
			if got.err != nil {
				t.Fatal(got.err)
			}
			token := accessTokenOf(t, got.status, got.body)
			if got := testwait.Receive(t, "the end that came after the trade", ended); got.err != nil {
				t.Fatal(got.err)
			}
			answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
			if err != nil || answer.Active != trade.goesOn {
				t.Errorf("the token that was traded before the end is live: %t (%v), want %t", answer.Active, err, trade.goesOn)
			}
		})
		t.Run("the end refuses at each level that the database gives a transaction "+name, func(t *testing.T) {
			t.Parallel()
			f := newNarrowingFixture(t, func(*oauth.Config) {})
			form := trade.form(t, f)
			other := f.onRepeatableRead(t)
			before := count(t, f)
			ending := f.holds(t)
			end := trade.end
			end.Reason, end.By = "a test ends it", "operator@example.com"
			if _, err := serviceends.StoreEnd(t.Context(), ending, end); err != nil {
				t.Fatal(err)
			}
			traded := other.sends(t, "/token", form, newKey(t))
			f.awaitsBehind(t, ending, 1, "the trade", traded)
			if err := ending.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the trade that waited for the end", traded)
			if description, _ := got.body["error_description"].(string); got.err != nil || got.status != http.StatusBadRequest || got.body["error"] != "invalid_grant" || !strings.Contains(description, serviceEnded) {
				t.Errorf("the trade that waited for the end = %d %v (%v), want 400 invalid_grant that names the end", got.status, got.body, got.err)
			}
			if after := count(t, f); after != before {
				t.Errorf("the refused trade left %d tokens, want the %d there were", after, before)
			}
		})
	}
}

func TestASignInBesideAnEndedMachineNeedsANewerMachineToken(t *testing.T) {
	t.Parallel()
	f := newNarrowingFixture(t, func(*oauth.Config) {})
	cutoff := time.Now().Add(-2 * time.Minute)
	form := func(issued time.Time) url.Values {
		return signInForm(f.personToken(t, person, deviceAudience, true, signInDomain),
			f.googleTokenAt(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(time.Hour).Unix()}), "ada-box")
	}
	key := newKey(t)
	signedIn := f.exchanged(t, form(cutoff.Add(-time.Minute)), key)
	f.ends(t, serviceends.End{Kind: serviceends.KindAccount, Record: pinnedMachine, At: cutoff})
	status, body := f.exchange(t, form(cutoff.Add(-time.Second)), key)
	if description, _ := body["error_description"].(string); status != http.StatusBadRequest || body["error"] != "invalid_grant" || !strings.Contains(description, serviceEnded) {
		t.Errorf("a sign-in beside the ended machine's token = %d %v, want 400 invalid_grant that names the end", status, body)
	}
	if answer := f.introspected(t, signedIn); !answer.Active || answer.Person != person {
		t.Errorf("the earlier sign-in's token = %+v, want it live as %s's", answer, person)
	}
	f.exchanged(t, form(cutoff.Add(2*time.Second)), key)
}

type sentAnswer struct {
	status int
	body   map[string]any
	err    error
}

func (f *fixture) sends(t *testing.T, path string, form url.Values, key *ecdsa.PrivateKey) <-chan sentAnswer {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpopProof(t, key, f.url+path))
	answered := make(chan sentAnswer, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- sentAnswer{err: err}
			return
		}
		defer resp.Body.Close()
		var body map[string]any
		err = json.NewDecoder(resp.Body).Decode(&body)
		answered <- sentAnswer{resp.StatusCode, body, err}
	}()
	return answered
}

func (f *fixture) holds(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := f.pool.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (f *fixture) awaitsBehind(t *testing.T, holder pgx.Tx, waiters int, call string, answered <-chan sentAnswer) {
	t.Helper()
	pid := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "it waits for the lock of the transaction before it", call, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, pid)
		return waiting, len(waiting) >= waiters
	})
}

func (f *signInFixture) onRepeatableRead(t *testing.T) *fixture {
	t.Helper()
	dsn, err := url.Parse(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := dsn.Query()
	params.Set("default_transaction_isolation", "repeatable read")
	dsn.RawQuery = strings.ReplaceAll(params.Encode(), "+", "%20")
	config := f.config
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	other := newFixtureOn(t, dsn.String(), func(c *oauth.Config) { c.Exchange = config })
	var level string
	if err := other.pool.QueryRow(t.Context(), `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("the second broker's transactions run at %q (%v), want repeatable read", level, err)
	}
	return other
}
