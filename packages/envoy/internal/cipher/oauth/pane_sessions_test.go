package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	fixedAccount = "system:serviceaccount:example-ns:example-fixed"
	fixedSession = "example-fixed-session"
)

func TestAPaneRegistrarWhoseEntryNamesNoPersonIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) {
		pods := c.Exchange.Registry.Pods().Kind()
		c.Exchange.PaneRegistrars = []identity.Account{{Kind: pods, Address: daemonAccount}, {Kind: pods, Address: personlessAccount}}
	}, listing([]kubernetes.AccountEntry{
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		{Account: personlessAccount, Session: personlessSession},
	}, nil))
	jkt := thumbprint(t, newKey(t))

	personless := kubernetes.Principal(personlessAccount)
	_, err := f.provider.RegisterPaneSession(context.Background(), personless, "pane-of-no-person", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), personless) {
		t.Fatalf("the registration of a machine whose entry names no person = %v, want oauth.ErrMachineRefused naming %s", err, personless)
	}

	stored, err := f.provider.RegisterPaneSession(context.Background(), kubernetes.Principal(daemonAccount), "pane-of-ada", jkt, 1)
	if err != nil || !stored.Applied || stored.JKT != jkt || stored.Generation != 1 {
		t.Fatalf("the registration of a machine whose entry names a person = %+v, %v, want it applied, bound to %s at generation 1", stored, err, jkt)
	}
}

// listsPaneRegistrars sets BROKER_PANE_REGISTRARS (ExchangeConfig.PaneRegistrars) to the
// ServiceAccounts accounts.
func listsPaneRegistrars(c *oauth.Config, accounts ...string) {
	pods := c.Exchange.Registry.Pods().Kind()
	c.Exchange.PaneRegistrars = nil
	for _, address := range accounts {
		c.Exchange.PaneRegistrars = append(c.Exchange.PaneRegistrars, identity.Account{Kind: pods, Address: address})
	}
}

// paneReplica is a broker restarted on f's database whose exchange entries changes change, as
// replica is, and whose BROKER_PANE_REGISTRARS lists account and daemonAccount.
func (f *exchangeFixture) paneReplica(t *testing.T, changes ...func(*identities)) *exchangeFixture {
	t.Helper()
	id := f.identities
	for _, change := range changes {
		change(&id)
	}
	config := f.config
	config.Registry = id.registry(t)
	inner := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = config
		listsPaneRegistrars(c, account, daemonAccount)
	})
	r := &exchangeFixture{fixture: inner, cluster: f.cluster, clusterKey: f.clusterKey, githubIssuer: f.githubIssuer, githubKey: f.githubKey, identities: id, config: config}
	r.warmKeys(t, r.publishedKeys())
	return r
}

func (f *exchangeFixture) registersPane(t *testing.T, machine, session string, key *ecdsa.PrivateKey, generation int64) {
	t.Helper()
	if _, err := f.provider.RegisterPaneSession(t.Context(), machine, session, thumbprint(t, key), generation); err != nil {
		t.Fatalf("%s's registration of %s at generation %d: %v", machine, session, generation, err)
	}
}

func (f *exchangeFixture) paneTrades(t *testing.T, what, machine, session string, key *ecdsa.PrivateKey) {
	t.Helper()
	status, body := f.exchange(t, exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, session), key)
	if status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("%s = %d %v, want 200 with an access token", what, status, body)
	}
}

func (f *exchangeFixture) paneRefused(t *testing.T, what, machine, session string, key *ecdsa.PrivateKey) {
	t.Helper()
	status, body := f.exchange(t, exchangeForm(machine, oauthwire.SubjectTokenTypePaneSession, session), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("%s = %d %v, want 400 invalid_grant and no access token", what, status, body)
	}
}

// paneBinding is session's binding as "<principal> pane=<pane>".
func (f *exchangeFixture) paneBinding(t *testing.T, session string) string {
	t.Helper()
	var principal string
	var pane bool
	if err := f.pool.QueryRow(t.Context(), `select principal, pane from oauth_session_bindings where session = $1`, session).Scan(&principal, &pane); err != nil {
		t.Fatalf("read the binding of %s: %v", session, err)
	}
	return fmt.Sprintf("%s pane=%t", principal, pane)
}

// A pane's trade takes a session name from another machine of its person only while that machine
// last claimed the name through a pane's trade. One account's pane claims the name; the account's
// entry then changes to fix no session (a replica that lists it so), and its pod claims the name
// through a pod's trade under the same principal. The pane of another machine of the person is
// refused until the account's pane claims the name again.
func TestAPodClaimOfAPaneHeldNameEndsTheTakeOfAnotherMachinesPane(t *testing.T) {
	t.Parallel()
	const session, own, pod = "implementer-pane-f1", "example-worker-own", "pod-uid-f1"
	f := newExchangeFixture(t, func(c *oauth.Config) { listsPaneRegistrars(c, account, daemonAccount) }, listing([]kubernetes.AccountEntry{
		{Account: account, Project: project, Person: person, Session: own},
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
	}, nil))
	changed := f.replica(t, listing([]kubernetes.AccountEntry{
		{Account: account, Project: project, Person: person},
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
	}, nil))
	holder, other := kubernetes.Principal(account), kubernetes.Principal(daemonAccount)
	holderKey, otherKey := newKey(t), newKey(t)

	f.registersPane(t, holder, session, holderKey, 1)
	f.paneTrades(t, "the holder's pane's trade", holder, session, holderKey)
	changed.registers(t, account, pod, session)
	if status, body := changed.exchange(t, exchangeForm(changed.podToken(t, pod, nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t)); status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("the holder's pod's trade once its entry fixes no session = %d %v, want 200 with an access token", status, body)
	}
	f.registersPane(t, other, session, otherKey, 1)
	f.paneRefused(t, "the other machine's pane's trade once the holder's pod claimed "+session, other, session, otherKey)
	if got, want := f.paneBinding(t, session), holder+" pane=false"; got != want {
		t.Fatalf("once the holder's pod claimed %s, its binding reads %s, want %s", session, got, want)
	}

	f.paneTrades(t, "the holder's pane's trade after its pod's", holder, session, holderKey)
	if got, want := f.paneBinding(t, session), holder+" pane=true"; got != want {
		t.Fatalf("once the holder's pane claimed %s again, its binding reads %s, want %s", session, got, want)
	}
	f.paneTrades(t, "the other machine's pane's trade once the holder's pane claimed the name again", other, session, otherKey)
	if got, want := f.paneBinding(t, session), other+" pane=true"; got != want {
		t.Fatalf("once the other machine's pane took %s, its binding reads %s, want %s", session, got, want)
	}
}

// A session name stays its person's once the machine whose pane last claimed it acts for another
// person. One machine registers the name; a second machine of the same person registers it and
// its pane claims it; the broker restarts with the second machine's entry naming another person.
// The moved machine's pane and its registration of the name are refused. The first machine's pane
// takes the name back, under its still-live registration or after the first machine registers the
// name again, since a name held through a pane's trade belongs to the person its registration
// records, not to the one its holder's entry names now.
func TestAPaneHeldNameStaysItsPersonsOnceItsHolderActsForAnother(t *testing.T) {
	t.Parallel()
	const session, own = "move-s", "example-worker-own"
	entries := func(movedPerson, movedProject string) func(*identities) {
		return listing([]kubernetes.AccountEntry{
			{Account: account, Project: movedProject, Person: movedPerson, Session: own},
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		}, nil)
	}
	for _, order := range []struct {
		what           string
		registersFirst bool
	}{{"the first machine registers again, then trades", true}, {"the first machine trades under its live registration", false}} {
		t.Run(order.what, func(t *testing.T) {
			t.Parallel()
			f := newExchangeFixture(t, func(c *oauth.Config) { listsPaneRegistrars(c, account, daemonAccount) }, entries(person, project))
			first, moved := kubernetes.Principal(daemonAccount), kubernetes.Principal(account)
			firstKey, movedKey := newKey(t), newKey(t)
			f.registersPane(t, first, session, firstKey, 1)
			f.registersPane(t, moved, session, movedKey, 1)
			f.paneTrades(t, "the second machine's pane's trade", moved, session, movedKey)
			restarted := f.paneReplica(t, entries(otherPerson, otherProject))

			restarted.paneRefused(t, "the moved machine's pane's trade", moved, session, movedKey)
			if order.registersFirst {
				restarted.registersPane(t, first, session, firstKey, 2)
			}
			restarted.paneTrades(t, "the first machine's pane's trade while the moved machine holds the name", first, session, firstKey)
			if got, want := restarted.paneBinding(t, session), first+" pane=true"; got != want {
				t.Fatalf("once the first machine's pane traded under %s, its binding reads %s, want %s", session, got, want)
			}
			var held *oauthstore.PaneSessionHeldError
			if _, err := restarted.provider.RegisterPaneSession(t.Context(), moved, session, thumbprint(t, movedKey), 2); !errors.As(err, &held) {
				t.Fatalf("the moved machine's registration of %s = %v, want *oauthstore.PaneSessionHeldError", session, err)
			}
		})
	}
}

// fixedPaneFixture lists an ordinary daemon as the one pane registrar, beside an entry that is not a
// registrar and fixes a session of its own.
func fixedPaneFixture(t *testing.T) *exchangeFixture {
	t.Helper()
	return newExchangeFixture(t, func(c *oauth.Config) { listsPaneRegistrars(c, daemonAccount) }, listing([]kubernetes.AccountEntry{
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		{Account: fixedAccount, Project: project, Person: person, Session: fixedSession},
	}, nil))
}

// TestAPaneRegistrarCannotRegisterASessionAnEntryFixes: the ordinary registrar cannot register a name
// that another machine's entry fixes, and the refusal leaves no row.
func TestAPaneRegistrarCannotRegisterASessionAnEntryFixes(t *testing.T) {
	t.Parallel()
	f := fixedPaneFixture(t)
	jkt := thumbprint(t, newKey(t))
	daemon := kubernetes.Principal(daemonAccount)
	stored, err := f.provider.RegisterPaneSession(t.Context(), daemon, fixedSession, jkt, 1)
	if !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("the ordinary registrar's pane registration of %s = %+v, %v; want exchange.ErrSessionInvalid", fixedSession, stored, err)
	}
	if bound, _, err := f.store.PaneSessionRegistered(t.Context(), daemon, fixedSession); err != nil || bound != "" {
		t.Errorf("the refused registration of %s left a live row bound to %q (%v); want none", fixedSession, bound, err)
	}
}

// TestAPaneRowUnderAFixedSessionTradesNothing writes rows as an older broker could have left them.
// The ordinary trade reserves each fixed name first. The name's hold then expires before the
// fixed-name trade, so only the pane rule can refuse it, with the same answer as an unregistered name.
func TestAPaneRowUnderAFixedSessionTradesNothing(t *testing.T) {
	t.Parallel()
	f := fixedPaneFixture(t)
	daemon := kubernetes.Principal(daemonAccount)
	var unregistered map[string]any
	for _, row := range []struct {
		name, session string
		trades        bool
	}{
		{"ordinary registrar", "daemon-pane", true},
		{"ordinary registrar under another machine's fixed session", fixedSession, false},
	} {
		key := newKey(t)
		if _, err := f.store.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: daemon, Person: person}, row.session, thumbprint(t, key), 1); err != nil {
			t.Fatalf("%s: write the pane registration row: %v", row.name, err)
		}
		if row.session == fixedSession {
			lapsed, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, row.session)
			if err != nil || lapsed.RowsAffected() != 1 {
				t.Fatalf("%s: lapse the entry's hold: %d rows, %v; want 1", row.name, lapsed.RowsAffected(), err)
			}
		}
		status, body := f.exchange(t, exchangeForm(daemon, oauthwire.SubjectTokenTypePaneSession, row.session), key)
		if row.trades {
			accessTokenOf(t, status, body)
			status, unregistered = f.exchange(t, exchangeForm(daemon, oauthwire.SubjectTokenTypePaneSession, "never-registered-pane"), key)
			if status != http.StatusBadRequest || unregistered["error"] != "invalid_grant" || unregistered["access_token"] != nil {
				t.Fatalf("unregistered pane trade = %d %v; want 400 invalid_grant and no access token", status, unregistered)
			}
			continue
		}
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("%s's pane trade = %d %v; want 400 invalid_grant and no access token", row.name, status, body)
		}
		if !reflect.DeepEqual(body, unregistered) {
			t.Errorf("%s's pane trade answered %v; want the unregistered pane's answer %v", row.name, body, unregistered)
		}
	}
}

func TestFixedPaneRefusalPrecedesLookup(t *testing.T) {
	t.Parallel()
	f := fixedPaneFixture(t)
	daemon := kubernetes.Principal(daemonAccount)
	key := newKey(t)
	trade := func(session string) (int, map[string]any) {
		return f.exchange(t, exchangeForm(daemon, oauthwire.SubjectTokenTypePaneSession, session), key)
	}
	wantStatus, wantBody := trade("never-registered-pane")
	if wantStatus != http.StatusBadRequest || wantBody["error"] != "invalid_grant" {
		t.Fatalf("unregistered pane trade = %d %v; want 400 invalid_grant", wantStatus, wantBody)
	}
	if _, err := f.pool.Exec(t.Context(), `alter table oauth_pane_sessions rename to unavailable_pane_sessions`); err != nil {
		t.Fatal(err)
	}
	if status, body := trade("ordinary-pane"); status != http.StatusInternalServerError || body["error"] != "server_error" {
		t.Fatalf("ordinary pane with its table unavailable = %d %v; want 500 server_error", status, body)
	}
	if status, body := trade(fixedSession); status != wantStatus || !reflect.DeepEqual(body, wantBody) {
		t.Errorf("fixed pane %s with its table unavailable = %d %v; want %d %v", fixedSession, status, body, wantStatus, wantBody)
	}
}
