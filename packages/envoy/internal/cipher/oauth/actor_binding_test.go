package oauth_test

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "theorem-session"
)

func pilotFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(*oauth.Config) {}, nil)
}

// pilotSettings is BROKER_ACTOR_PILOT, and the exchange entry it adds, for a pilot whose registrar
// may grant grantPerson and grantProject.
func pilotSettings(grantPerson, grantProject string) (exchange.ActorPilot, google.GoogleEntry) {
	return exchange.ActorPilot{Account: signInMachine, Subject: "110" + signInMachine, ActorUID: pilotUID,
			Registrar: registrar, Owner: pilotOwner, Session: pilotSession, Person: grantPerson, Project: grantProject},
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Project: grantProject, Person: grantPerson, Session: pilotSession}
}

func pilotFixtureWith(t *testing.T, adjust func(*oauth.Config), accounts []kubernetes.AccountEntry) *signInFixture {
	t.Helper()
	pilot, entry := pilotSettings(person, project)
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.ActorPilot = &pilot
		adjust(c)
	}, listing(accounts, nil, entry))
}

// reconfigured is a second broker on f's database whose settings let the pilot's registrar grant
// grantPerson and grantProject, as a changed BROKER_ACTOR_PILOT would.
func (f *signInFixture) reconfigured(t *testing.T, grantPerson, grantProject string) *fixture {
	t.Helper()
	pilot, entry := pilotSettings(grantPerson, grantProject)
	id := f.identities
	id.machines = []google.GoogleEntry{entry}
	config := f.config
	config.Registry, config.ActorPilot = id.registry(t), &pilot
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	return newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
}

// pilotPaneFixture lists the pilot as a pane registrar beside an ordinary daemon, as a
// misconfigured broker would, so only the pilot fences stand between the pilot and a pane trade.
func pilotPaneFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.PaneRegistrars = []identity.Account{
			{Kind: google.Kind, Address: signInMachine},
			{Kind: c.Exchange.Registry.Pods().Kind(), Address: daemonAccount},
		}
	}, []kubernetes.AccountEntry{{Account: daemonAccount, Project: project, Person: person, Session: daemonSession}})
}

// TestPilotRegistersNoPaneSession's ordinary registration takes the name the pilot was refused,
// which a name the refusal left bound to the pilot would refuse as held.
func TestPilotRegistersNoPaneSession(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	jkt := thumbprint(t, newKey(t))
	pilot := google.Principal(signInMachine)
	stored, err := f.provider.RegisterPaneSession(t.Context(), pilot, "pilot-pane", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), pilot) {
		t.Fatalf("the pilot's pane registration = %+v, %v; want oauth.ErrMachineRefused naming %s", stored, err, pilot)
	}
	if bound, err := f.store.PaneSessionRegistered(t.Context(), pilot, "pilot-pane"); err != nil || bound != "" {
		t.Fatalf("the pilot's refused registration left a live row bound to %q (%v); want none", bound, err)
	}
	stored, err = f.provider.RegisterPaneSession(t.Context(), kubernetes.Principal(daemonAccount), "pilot-pane", jkt, 1)
	if err != nil || !stored.Applied {
		t.Fatalf("the ordinary registrar's pane registration of the name the pilot was refused = %+v, %v; want it applied", stored, err)
	}
}

// TestPilotPaneRowTradesNothing writes the registration rows to the store directly, as a row left
// from before the pilot was configured would be, so the trade's own fence is the one tested.
func TestPilotPaneRowTradesNothing(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	for _, row := range []struct {
		name, machine, session string
		trades                 bool
	}{
		{"pilot", google.Principal(signInMachine), "pilot-pane", false},
		{"ordinary registrar", kubernetes.Principal(daemonAccount), "daemon-pane", true},
	} {
		key := newKey(t)
		if _, err := f.store.RegisterPaneSession(t.Context(), row.machine, row.session, thumbprint(t, key), 1); err != nil {
			t.Fatalf("%s: write the pane registration row: %v", row.name, err)
		}
		status, body := f.exchange(t, exchangeForm(row.machine, oauthwire.SubjectTokenTypePaneSession, row.session), key)
		if row.trades {
			accessTokenOf(t, status, body)
		} else if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("%s's pane trade = %d %v; want 400 invalid_grant and no access token", row.name, status, body)
		}
	}
}

// pilotBinding is a registration of key for the pilot's session that grants what the pilot's
// settings let its registrar grant: the pilot's person and its one project, by name.
func pilotBinding(t *testing.T, key *ecdsa.PrivateKey, gen int64) oauthstore.ActorBinding {
	t.Helper()
	return oauthstore.ActorBinding{ActorUID: pilotUID, Session: pilotSession, Generation: gen, Thumbprint: thumbprint(t, key),
		Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
}

func registerPilot(t *testing.T, f *signInFixture, key *ecdsa.PrivateKey, gen int64) oauthstore.ActorBinding {
	t.Helper()
	b, err := f.provider.RegisterActorBinding(t.Context(), registrar, pilotBinding(t, key, gen))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPilotRegistrationGrantsNoMoreThanItsRegistrarHolds(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	for _, row := range []struct {
		name  string
		grant func(*oauthstore.ActorBinding)
		want  error
	}{
		{"another person", func(b *oauthstore.ActorBinding) { b.Person = otherPerson }, oauth.ErrActorGrantBeyondAuthority},
		{"another project", func(b *oauthstore.ActorBinding) { b.Projects = []string{otherProject} }, oauth.ErrActorGrantBeyondAuthority},
		{"a second project", func(b *oauthstore.ActorBinding) { b.Projects = []string{project, otherProject} }, oauth.ErrActorGrantBeyondAuthority},
		{"every project its person sees", func(b *oauthstore.ActorBinding) { b.ProjectScope = oauthwire.ProjectScopePerson }, oauth.ErrActorGrantBeyondAuthority},
		{"no grant", func(b *oauthstore.ActorBinding) { b.Person, b.ProjectScope, b.Projects = "", "", nil }, oauth.ErrActorBindingInvalid},
	} {
		b := pilotBinding(t, key, 1)
		row.grant(&b)
		if stored, err := f.provider.RegisterActorBinding(t.Context(), registrar, b); !errors.Is(err, row.want) {
			t.Errorf("a registration granting %s = %+v, %v; want %v", row.name, stored, err, row.want)
		}
	}
	if b, err := f.store.ActorBindingForSession(t.Context(), pilotSession); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Fatalf("the refused registrations left the binding %+v (%v); want none", b, err)
	}
	stored := registerPilot(t, f, key, 1)
	if stored.Person != person || stored.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(stored.Projects, []string{project}) {
		t.Fatalf("the registration within the registrar's authority stored %+v; want %s, %s and [%s]", stored, person, oauthwire.ProjectScopeNamed, project)
	}
}

// TestPilotIssuesAndRenewsTheRowsGrantAfterItsSettingsChange serves the registered binding through a
// broker whose settings no longer let the registrar grant the row's person or project, so a grant
// derived from the settings and the row's grant differ.
func TestPilotIssuesAndRenewsTheRowsGrantAfterItsSettingsChange(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	changed := f.reconfigured(t, otherPerson, otherProject)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, _, body := changed.post(t, "/token", form, key)
	issued := accessTokenOf(t, status, body)
	status, _, body = changed.post(t, "/actor-bindings/"+b.ID+"/renew", nil, key)
	renewed := accessTokenOf(t, status, body)
	for _, minted := range []struct{ name, token string }{{"issued", issued}, {"renewed", renewed}} {
		answer := f.introspected(t, minted.token)
		if !answer.Active || answer.Person != person || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
			t.Errorf("the %s token grants %s, %s %v; want the row's %s, %s [%s]", minted.name,
				answer.Person, answer.ProjectScope, answer.Projects, person, oauthwire.ProjectScopeNamed, project)
		}
	}
}

func TestPilotExchangeRequiresRegisteredKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("unregistered key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	key := newKey(t)
	registerPilot(t, f, key, 1)
	status, body = f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("different key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	if body["credential_id"] != nil {
		t.Fatal("pilot exchange issued a machine launcher credential")
	}
}

func TestPilotEndBeforeRegistrationCannotBeUndone(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	binding := pilotBinding(t, key, 1)
	if err := f.provider.EndActorBinding(t.Context(), registrar, binding); err != nil {
		t.Fatalf("end before registration: %v", err)
	}
	if _, err := f.provider.RegisterActorBinding(t.Context(), registrar, binding); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Errorf("delayed registration: got %v, want binding unavailable", err)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("ended generation: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	registerPilot(t, f, key, 2)
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
}

func TestPilotRenewsThreeTimesWithOnlyTheBoundKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	path := "/actor-bindings/" + b.ID + "/renew"
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew before bootstrap = %d, want 400", status)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	check := func(status int, body map[string]any, generation int64) string {
		t.Helper()
		token := accessTokenOf(t, status, body)
		if body["owner"] != pilotOwner || body["binding_generation"] != float64(generation) {
			t.Fatalf("mint returned owner=%v and binding_generation=%v, want %s and %d", body["owner"], body["binding_generation"], pilotOwner, generation)
		}
		answer := f.introspected(t, token)
		if !answer.Active || answer.Owner != pilotOwner || answer.BindingGeneration != generation || answer.ActorUID != pilotUID ||
			answer.Thumbprint != thumbprint(t, key) || answer.Session != pilotSession || answer.Person != person || len(answer.Projects) != 1 || answer.Projects[0] != project {
			t.Fatalf("actor token introspection: %+v", answer)
		}
		return token
	}
	tokens := []string{check(status, body, 1)}
	if status, _, _ := f.post(t, path, nil, newKey(t)); status != http.StatusBadRequest {
		t.Fatalf("renew with another key = %d, want 400", status)
	}
	for range 3 {
		status, _, body := f.post(t, path, nil, key)
		token := check(status, body, 1)
		if slices.Contains(tokens, token) {
			t.Fatalf("renewal %d reused an access token", len(tokens))
		}
		tokens = append(tokens, token)
	}
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	for i, token := range tokens {
		if answer := f.introspected(t, token); answer.Active {
			t.Errorf("token %d is still active after ending its binding", i)
		}
	}
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew after end = %d, want 400", status)
	}
	next := registerPilot(t, f, key, 2)
	if next.ID == b.ID {
		t.Fatal("a new generation reused the old binding ID")
	}
	status, body = f.exchange(t, form, key)
	token := check(status, body, 2)
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	if answer := f.introspected(t, token); !answer.Active || answer.BindingGeneration != 2 {
		t.Fatalf("ending generation 1 touched the newer token: %+v", answer)
	}
}
