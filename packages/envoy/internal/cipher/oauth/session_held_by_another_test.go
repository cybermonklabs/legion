package oauth_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (f *fixture) introspectsHeldByAnother(t *testing.T, what, token, login, session string, want bool) {
	t.Helper()
	single, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil {
		t.Fatalf("introspect %s: %v", what, err)
	}
	batch, err := f.provider.IntrospectBatch(t.Context(), []string{token, "no token", token}, testReader)
	if err != nil || len(batch) != 3 || batch[0].Err != nil || batch[2].Err != nil {
		t.Fatalf("introspect %s in a batch: %+v, %v", what, batch, err)
	}
	for route, answer := range map[string]oauthwire.Introspection{"alone": single, "first in a batch": batch[0].Answer, "last in a batch": batch[2].Answer} {
		if !answer.Active || answer.Person != login || answer.Session != session || answer.SessionHeldByAnother != want {
			t.Errorf("%s, introspected %s: active=%t person=%s session=%s held by another=%t; want a live token of %s for %s and %t",
				what, route, answer.Active, answer.Person, answer.Session, answer.SessionHeldByAnother, login, session, want)
		}
		admittedByEveryVerifier := answer.Scope != oauthwire.ScopeApprove
		if caller, err := ciphertoken.SessionCaller(answer); admittedByEveryVerifier && (err != nil || caller.SessionHeldByAnother != want) {
			t.Errorf("%s, introspected %s, is read as held by another=%t, %v; want %t", what, route, caller.SessionHeldByAnother, err, want)
		}
	}
}

func (f *signInFixture) handsOver(session, from, to string) {
	f.store.SetSessionHandovers([]oauthstore.SessionHandover{{Session: session, From: from, To: to}})
}

func TestATokenOutlivesTheHandoverOfItsSessionAndSaysSo(t *testing.T) {
	t.Parallel()
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Approve = approveSettings() })
	const session = "handed-from-ada-and-back"
	ada, mallory := exchange.PersonPrincipal(person), exchange.PersonPrincipal(otherPerson)
	trade := func(login string) string {
		t.Helper()
		status, body := personTrade(t, f, login, signInMachine, session)
		return accessTokenOf(t, status, body)
	}
	first := trade(person)
	status, body := f.exchange(t, f.placeholderForm(t, session), newKey(t))
	grantID, _ := body[oauthwire.ExtraGrantID].(string)
	if status != http.StatusOK || grantID == "" {
		t.Fatalf("ada's placeholder trade = %d %v; want 200 and a grant", status, body)
	}
	f.introspectsHeldByAnother(t, "ada's token before the handover", first, person, session, false)

	f.handsOver(session, ada, mallory)
	others := trade(otherPerson)
	grant, err := oauthstore.ApproveGrants{Store: oauthstore.New(f.pool)}.MintedByID(t.Context(), strings.TrimPrefix(grantID, "approve:"))
	if err != nil {
		t.Fatal(err)
	}
	minted, err := f.provider.MintGrantToken(t.Context(), grant, thumbprint(t, newKey(t)))
	if err != nil {
		t.Fatal(err)
	}
	f.introspectsHeldByAnother(t, "ada's token from before the handover", first, person, session, true)
	f.introspectsHeldByAnother(t, "the token made after the handover from ada's grant of before it", minted, person, session, true)
	f.introspectsHeldByAnother(t, "the new holder's token", others, otherPerson, session, false)

	f.handsOver(session, mallory, ada)
	again := trade(person)
	f.introspectsHeldByAnother(t, "ada's token once ada has the name back", again, person, session, false)
	f.introspectsHeldByAnother(t, "ada's first token once ada has the name back", first, person, session, false)
	f.introspectsHeldByAnother(t, "the token of the holder between", others, otherPerson, session, true)
}

func TestOfTwoTradesOfOneNameAtOnceOnlyTheHoldersTokenIsItsHolders(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	for _, order := range [][]string{{person, otherPerson}, {otherPerson, person}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			session := "traded-by-two-at-once-" + strings.TrimSuffix(order[0], "@"+signInDomain)
			status, body := personTrade(t, f, person, signInMachine, session)
			accessTokenOf(t, status, body)
			f.handsOver(session, exchange.PersonPrincipal(person), exchange.PersonPrincipal(otherPerson))

			claim, err := f.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = claim.Rollback(t.Context()) }()
			if _, err := claim.Exec(t.Context(), `select 1 from oauth_session_bindings where session = $1 for update`, session); err != nil {
				t.Fatal(err)
			}
			type traded struct {
				status int
				body   map[string]any
			}
			trades := make(map[string]chan traded)
			for waiting, login := range order {
				form := signInForm(f.personToken(t, login, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), session)
				key, done := newKey(t), make(chan traded, 1)
				trades[login] = done
				go func() {
					status, body := f.exchange(t, form, key)
					done <- traded{status, body}
				}()
				testwait.Eventually(t, login+"'s trade to wait for the name's row", func() bool {
					return len(storetest.LockWaitersBehind(t, f.pool, claim.Conn().PgConn().PID())) == waiting+1
				})
			}
			if err := claim.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			earlier, holder := testwait.Receive(t, person+"'s trade", trades[person]), testwait.Receive(t, otherPerson+"'s trade", trades[otherPerson])
			if order[0] == person {
				f.introspectsHeldByAnother(t, person+"'s token", accessTokenOf(t, earlier.status, earlier.body), person, session, true)
			} else {
				refusedTheName(t, earlier.status, earlier.body, session)
			}
			f.introspectsHeldByAnother(t, otherPerson+"'s token", accessTokenOf(t, holder.status, holder.body), otherPerson, session, false)
		})
	}
}

func TestANameHandedToAnAccountIsHeldByThePersonItsEntryNames(t *testing.T) {
	t.Parallel()
	for _, entry := range []struct {
		name, person string
		another      bool
	}{{"another person", otherPerson, true}, {"the same person in capitals", strings.ToUpper(person), false}} {
		t.Run(entry.name, func(t *testing.T) {
			f := newSignInFixtureWith(t, func(*oauth.Config) {}, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: entry.person}}, nil,
				google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
			const session, pod = "handed-to-an-account", "pod-uid-of-the-account"
			status, body := personTrade(t, f, person, signInMachine, session)
			first := accessTokenOf(t, status, body)
			f.handsOver(session, exchange.PersonPrincipal(person), kubernetes.Principal(account))
			f.registers(t, account, pod, session)
			accounts := f.exchanged(t, exchangeForm(f.podToken(t, pod, nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
			f.introspectsHeldByAnother(t, "the token of the person before the account", first, person, session, entry.another)
			f.introspectsHeldByAnother(t, "the account's token", accounts, entry.person, session, false)
		})
	}
}

func TestPeopleWhoTakeTurnsOnAMachinesNameEachKeepIt(t *testing.T) {
	t.Parallel()
	const session = "held-by-the-machine"
	f, _ := newEntryPersonMachine(t, session, func(*oauth.Config) {})
	tokens := make(map[string]string)
	for _, login := range []string{person, otherPerson} {
		status, body := personTrade(t, f, login, signInMachine, session)
		tokens[login] = accessTokenOf(t, status, body)
	}
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Fatalf("%s is held by %q, want the machine", session, holder)
	}
	for login, token := range tokens {
		f.introspectsHeldByAnother(t, login+"'s token", token, login, session, false)
	}
}

func TestThePilotsTokenKeepsItsNameOnceItsEntryNamesAnother(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	registerPilot(t, f, key, 1)
	token := f.exchanged(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	changed := f.reconfigured(t, func(pilot *exchange.ActorPilot, _ *oauth.ExchangeConfig) { pilot.Person = otherPerson })
	changed.introspectsHeldByAnother(t, "the pilot's token", token, person, pilotSession, false)
}
