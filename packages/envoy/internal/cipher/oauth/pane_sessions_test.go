package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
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
	_, err := f.provider.RegisterPaneSession(context.Background(), personless, serviceends.Origin{}, "pane-of-no-person", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), personless) {
		t.Fatalf("the registration of a machine whose entry names no person = %v, want oauth.ErrMachineRefused naming %s", err, personless)
	}

	stored, err := f.provider.RegisterPaneSession(context.Background(), kubernetes.Principal(daemonAccount), serviceends.Origin{}, "pane-of-ada", jkt, 1)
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
	if _, err := f.provider.RegisterPaneSession(t.Context(), machine, serviceends.Origin{}, session, thumbprint(t, key), generation); err != nil {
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
			if _, err := restarted.provider.RegisterPaneSession(t.Context(), moved, serviceends.Origin{}, session, thumbprint(t, movedKey), 2); !errors.As(err, &held) {
				t.Fatalf("the moved machine's registration of %s = %v, want *oauthstore.PaneSessionHeldError", session, err)
			}
		})
	}
}
