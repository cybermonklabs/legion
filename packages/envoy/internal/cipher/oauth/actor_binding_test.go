package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "example-session"

	fixedAccount = "system:serviceaccount:example-ns:example-fixed"
	fixedSession = "example-fixed-session"
)

func pilotFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(*oauth.Config) {}, nil)
}

// pilotSettings is BROKER_ACTOR_PILOT for a pilot whose registrar may grant the fixture's person
// and project.
func pilotSettings() exchange.ActorPilot {
	return exchange.ActorPilot{Account: signInMachine, Subject: "110" + signInMachine, ActorUID: pilotUID,
		Registrar: registrar, Owner: pilotOwner, Session: pilotSession, Person: person, Project: project}
}

// pilotEntry is the exchange entry BROKER_ACTOR_PILOT adds for pilot.
func pilotEntry(pilot exchange.ActorPilot) google.GoogleEntry {
	return google.GoogleEntry{Account: pilot.Account, Service: signInFleet, Project: pilot.Project, Person: pilot.Person, Session: pilot.Session}
}

func pilotFixtureWith(t *testing.T, adjust func(*oauth.Config), accounts []kubernetes.AccountEntry) *signInFixture {
	t.Helper()
	pilot := pilotSettings()
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.ActorPilot = &pilot
		adjust(c)
	}, listing(accounts, nil, pilotEntry(pilot)))
}

// reconfigured is a second broker on f's database whose BROKER_ACTOR_PILOT and exchange settings
// change alters, as a changed deployment would.
func (f *signInFixture) reconfigured(t *testing.T, change func(*exchange.ActorPilot, *oauth.ExchangeConfig)) *fixture {
	t.Helper()
	pilot, config := pilotSettings(), f.config
	change(&pilot, &config)
	id := f.identities
	id.machines = []google.GoogleEntry{pilotEntry(pilot)}
	config.Registry, config.ActorPilot = id.registry(t), &pilot
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	return newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
}

// pilotPaneFixture lists the pilot as a pane registrar beside an ordinary daemon, as a
// misconfigured broker would, so only the pilot fences stand between the pilot and a pane trade.
// A third entry, which is not a registrar, fixes a session of its own.
func pilotPaneFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.PaneRegistrars = []identity.Account{
			{Kind: google.Kind, Address: signInMachine},
			{Kind: c.Exchange.Registry.Pods().Kind(), Address: daemonAccount},
		}
	}, []kubernetes.AccountEntry{
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		{Account: fixedAccount, Project: project, Person: person, Session: fixedSession},
	})
}

// TestPilotRegistersNoPaneSession's ordinary registration takes the name the pilot was refused,
// which a name the refusal left bound to the pilot would refuse as held.
// The ordinary registrar cannot register a name that either the pilot or another machine fixes.
func TestPilotRegistersNoPaneSession(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	jkt := thumbprint(t, newKey(t))
	pilot, daemon := google.Principal(signInMachine), kubernetes.Principal(daemonAccount)
	stored, err := f.provider.RegisterPaneSession(t.Context(), pilot, "pilot-pane", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), pilot) {
		t.Fatalf("the pilot's pane registration = %+v, %v; want oauth.ErrMachineRefused naming %s", stored, err, pilot)
	}
	if bound, _, err := f.store.PaneSessionRegistered(t.Context(), pilot, "pilot-pane"); err != nil || bound != "" {
		t.Fatalf("the pilot's refused registration left a live row bound to %q (%v); want none", bound, err)
	}
	stored, err = f.provider.RegisterPaneSession(t.Context(), daemon, "pilot-pane", jkt, 1)
	if err != nil || !stored.Applied {
		t.Fatalf("the ordinary registrar's pane registration of the name the pilot was refused = %+v, %v; want it applied", stored, err)
	}
	for _, fixed := range []string{pilotSession, fixedSession} {
		stored, err := f.provider.RegisterPaneSession(t.Context(), daemon, fixed, jkt, 1)
		if !errors.Is(err, exchange.ErrSessionInvalid) {
			t.Errorf("the ordinary registrar's pane registration of %s = %+v, %v; want exchange.ErrSessionInvalid", fixed, stored, err)
		}
		if bound, _, err := f.store.PaneSessionRegistered(t.Context(), daemon, fixed); err != nil || bound != "" {
			t.Errorf("the refused registration of %s left a live row bound to %q (%v); want none", fixed, bound, err)
		}
	}
}

// TestPilotPaneRowTradesNothing writes rows as an older broker could have left them. The ordinary
// trade reserves each fixed name first. The name's hold then expires before the fixed-name trade,
// so only the pane rule can refuse it, with the same answer as an unregistered name.
func TestPilotPaneRowTradesNothing(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	daemon := kubernetes.Principal(daemonAccount)
	var unregistered map[string]any
	for _, row := range []struct {
		name, machine, session string
		trades                 bool
	}{
		{"ordinary registrar", daemon, "daemon-pane", true},
		{"pilot", google.Principal(signInMachine), "pilot-pane", false},
		{"ordinary registrar under the pilot's session", daemon, pilotSession, false},
		{"ordinary registrar under another machine's fixed session", daemon, fixedSession, false},
	} {
		key := newKey(t)
		if _, err := f.store.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: row.machine, Person: person}, row.session, thumbprint(t, key), 1); err != nil {
			t.Fatalf("%s: write the pane registration row: %v", row.name, err)
		}
		if row.session == pilotSession || row.session == fixedSession {
			lapsed, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, row.session)
			if err != nil || lapsed.RowsAffected() != 1 {
				t.Fatalf("%s: lapse the entry's hold: %d rows, %v; want 1", row.name, lapsed.RowsAffected(), err)
			}
		}
		status, body := f.exchange(t, exchangeForm(row.machine, oauthwire.SubjectTokenTypePaneSession, row.session), key)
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
	f := pilotPaneFixture(t)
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
	for _, fixed := range []string{pilotSession, fixedSession} {
		if status, body := trade(fixed); status != wantStatus || !reflect.DeepEqual(body, wantBody) {
			t.Errorf("fixed pane %s with its table unavailable = %d %v; want %d %v", fixed, status, body, wantStatus, wantBody)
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
// derived from the settings and the row's grant differ, also where the request names projects.
func TestPilotIssuesAndRenewsTheRowsGrantAfterItsSettingsChange(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	changed := f.reconfigured(t, func(pilot *exchange.ActorPilot, _ *oauth.ExchangeConfig) {
		pilot.Person, pilot.Project = otherPerson, otherProject
	})
	token := f.machineToken(t, signInMachine, machineAudience, true)
	issue := func(projects string) (int, map[string]any) {
		t.Helper()
		form := exchangeForm(token, oauthwire.SubjectTokenTypeGoogle, pilotSession)
		if projects != "" {
			form.Set(oauthwire.FormProjects, projects)
		}
		status, _, body := changed.post(t, "/token", form, key)
		return status, body
	}
	status, body := issue("")
	issued := accessTokenOf(t, status, body)
	status, body = issue(project)
	named := accessTokenOf(t, status, body)
	status, _, body = changed.post(t, "/actor-bindings/"+b.ID+"/renew", nil, key)
	renewed := accessTokenOf(t, status, body)
	for _, minted := range []struct{ name, token string }{{"issued", issued}, {"issued for the row's project by name", named}, {"renewed", renewed}} {
		answer := f.introspected(t, minted.token)
		if !answer.Active || answer.Person != person || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
			t.Errorf("the %s token grants %s, %s %v; want the row's %s, %s [%s]", minted.name,
				answer.Person, answer.ProjectScope, answer.Projects, person, oauthwire.ProjectScopeNamed, project)
		}
	}
	status, body = issue(otherProject)
	expectTrade(t, "issuance naming the settings' project, which the row does not grant", status, body, http.StatusBadRequest, "invalid_request", "")
}

// TestPilotHoldAndProjectChecksReadTheRowsGrant serves the binding through a broker whose
// settings grant another person, whom Dispatch does not hold, and another project, which that
// person sees, so only checks of the row's person and project refuse.
func TestPilotHoldAndProjectChecksReadTheRowsGrant(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project:      {Visibility: "private", Listed: []string{person}},
		otherProject: {Visibility: "private", Listed: []string{otherPerson}},
	}, person, otherPerson)
	f := pilotFixtureWith(t, d.configure, nil)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	changed := f.reconfigured(t, func(pilot *exchange.ActorPilot, c *oauth.ExchangeConfig) {
		pilot.Person, pilot.Project = otherPerson, otherProject
		c.Projects, c.Hold = d.access, d.gate
	})
	trade := func(while string, wantStatus int, code string) {
		t.Helper()
		status, _, body := changed.post(t, "/token", form, key)
		expectTrade(t, "issuance "+while, status, body, wantStatus, code, "")
		status, _, body = changed.post(t, "/actor-bindings/"+b.ID+"/renew", nil, key)
		expectTrade(t, "renewal "+while, status, body, wantStatus, code, "")
	}
	d.hold(person)
	trade("while Dispatch holds the row's person", http.StatusBadRequest, oauthwire.MembershipHeld)
	d.standIn.SetHeld(person, false)
	d.pastCache()
	trade("once Dispatch no longer holds the row's person", http.StatusOK, "")
	d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private"})
	d.pastCache()
	trade("once the row's person no longer sees the row's project", http.StatusBadRequest, "invalid_request")
	named := exchangeForm(form.Get("subject_token"), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	named.Set(oauthwire.FormProjects, project)
	status, _, body = changed.post(t, "/token", named, key)
	expectTrade(t, "issuance naming the row's project once its person no longer sees it", status, body, http.StatusBadRequest, "invalid_request", "")
}

const otherRegistrar = "system:serviceaccount:legion-system:another-registrar"

func TestPilotSettingsNamingAnotherActorRegistrarOwnerOrSessionStopItsBinding(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	token := f.machineToken(t, signInMachine, machineAudience, true)
	status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	accessTokenOf(t, status, body)
	for _, settings := range []struct {
		name   string
		change func(*exchange.ActorPilot)
		issues bool
	}{
		{"the actor, registrar, owner and session of the binding", func(*exchange.ActorPilot) {}, true},
		{"another actor UID", func(pilot *exchange.ActorPilot) { pilot.ActorUID = "another-actor-uid" }, false},
		{"another registrar", func(pilot *exchange.ActorPilot) { pilot.Registrar = otherRegistrar }, false},
		{"another owner", func(pilot *exchange.ActorPilot) { pilot.Owner = "another-owner" }, false},
		{"another session", func(pilot *exchange.ActorPilot) { pilot.Session = "another-pilot-session" }, false},
	} {
		session := pilotSession
		changed := f.reconfigured(t, func(pilot *exchange.ActorPilot, _ *oauth.ExchangeConfig) {
			settings.change(pilot)
			session = pilot.Session
		})
		for _, call := range []struct {
			name, path string
			form       url.Values
		}{
			{"issuance", "/token", exchangeForm(token, oauthwire.SubjectTokenTypeGoogle, session)},
			{"renewal", "/actor-bindings/" + b.ID + "/renew", nil},
		} {
			status, _, body := changed.post(t, call.path, call.form, key)
			what := call.name + " under settings naming " + settings.name
			if settings.issues {
				expectTrade(t, what, status, body, http.StatusOK, "", "")
			} else {
				expectTrade(t, what, status, body, http.StatusBadRequest, "invalid_grant", "")
			}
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

// TestPilotRegistrationTakesTheSessionName begins with a live claim from the pilot's old home.
// After registration the old holder and another account cannot trade, even after finite claims
// lapse. The pilot can still exchange with the registered key.
func TestPilotRegistrationTakesTheSessionName(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{
		{Account: account, Project: project, Person: person},
		{Account: otherAccount, Project: project, Person: person},
	})
	ctx := t.Context()
	if _, err := f.store.BindSession(ctx, pilotSession, kubernetes.Principal(account), false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.registers(t, account, "prior-pod", pilotSession)
	f.registers(t, otherAccount, "other-pod", pilotSession)
	pilotKey := newKey(t)
	binding := registerPilot(t, f, pilotKey, 1)
	pilotHasFixedHold(t, f, "after registration")
	refused := func(trade string, form url.Values) {
		t.Helper()
		if status, body := f.exchange(t, form, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Errorf("%s after the pilot's registration = %d %v; want 400 invalid_grant and no access token", trade, status, body)
		}
	}
	other := exchangeForm(f.podTokenOf(t, otherAccount, "other-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession)
	refused("the earlier holder's trade", exchangeForm(f.podTokenOf(t, account, "prior-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession))
	refused("another account's trade", other)
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second'
		where session = $1 and expires_at <> 'infinity'::timestamptz`, pilotSession); err != nil {
		t.Fatal(err)
	}
	refused("another account's trade once every finite claim on the name lapsed", other)
	aged, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilotSession)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("lapse the hold before the retry: %d rows, %v; want 1", aged.RowsAffected(), err)
	}
	if retried := registerPilot(t, f, pilotKey, 1); retried.ID != binding.ID {
		t.Errorf("an exact retry returned binding %s; want %s", retried.ID, binding.ID)
	}
	pilotHasFixedHold(t, f, "after an exact retry")
	status, body := f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), pilotKey)
	accessTokenOf(t, status, body)
	if body["owner"] != pilotOwner || body["binding_generation"] != float64(1) {
		t.Errorf("the pilot's bound exchange returned owner=%v and binding_generation=%v, want %s and 1", body["owner"], body["binding_generation"], pilotOwner)
	}
	pilotHasFixedHold(t, f, "after the pilot's exchange")
}

func pilotHasFixedHold(t *testing.T, f *signInFixture, when string) {
	t.Helper()
	var holder string
	var forever bool
	if err := f.pool.QueryRow(t.Context(), `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`,
		pilotSession).Scan(&holder, &forever); err != nil || holder != google.Principal(signInMachine) || !forever {
		t.Errorf("%s: session holder = %q, no expiry = %t (%v); want %s with no expiry", when, holder, forever, err, google.Principal(signInMachine))
	}
}

// lapsePilotHold puts the pilot's hold in the past, so only the next registration can make it
// permanent again before pilotHasFixedHold reads it.
func lapsePilotHold(t *testing.T, f *signInFixture, when string) {
	t.Helper()
	aged, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilotSession)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("%s: lapse the pilot's hold: %d rows, %v; want 1", when, aged.RowsAffected(), err)
	}
}

// withoutPilot is a second broker on f's database with no BROKER_ACTOR_PILOT, and so no pilot
// entry, as a replica runs that a rollout of the pilot settings has not reached yet.
func (f *signInFixture) withoutPilot(t *testing.T, adjust func(*oauth.Config)) *fixture {
	t.Helper()
	config, id := f.config, f.identities
	id.machines = nil
	config.Registry, config.ActorPilot = id.registry(t), nil
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	return newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = config
		adjust(c)
	})
}

// TestAReplicaWithoutThePilotSettingsKeepsThePilotsHold runs the reservation pass of a replica
// whose settings do not fix the pilot's session. The pass gives back a name only an earlier
// configuration fixed, but not the pilot's, which a live actor binding holds.
func TestAReplicaWithoutThePilotSettingsKeepsThePilotsHold(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	unfixed := holdAsAnEarlierConfiguration(t, f)
	registerPilot(t, f, newKey(t), 1)
	replica := f.withoutPilot(t, func(*oauth.Config) {})
	status, _, body := replica.post(t, "/token", exchangeForm("unregistered", oauthwire.SubjectTokenTypePaneSession, "unregistered-pane"), newKey(t))
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("the replica's unregistered pane trade, to run its reservation pass = %d %v, want 400 invalid_grant", status, body)
	}
	expectReleased(t, f, unfixed, "after the replica's reservation pass")
	pilotHasFixedHold(t, f, "after the reservation pass of a replica without the pilot settings")
}

// holdAsAnEarlierConfiguration holds a session name no setting fixes now with no expiry, as an
// earlier configuration's reservation pass left it, and answers the name.
func holdAsAnEarlierConfiguration(t *testing.T, f *signInFixture) string {
	t.Helper()
	const unfixed = "a-session-no-setting-fixes-now"
	if _, err := f.pool.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, 'infinity'::timestamptz)`,
		unfixed, kubernetes.Principal(account)); err != nil {
		t.Fatalf("hold %s as an earlier configuration did: %v", unfixed, err)
	}
	return unfixed
}

// expectReleased checks that a reservation pass gave session a finite expiry that has not passed.
func expectReleased(t *testing.T, f *signInFixture, session, when string) {
	t.Helper()
	var released bool
	if err := f.pool.QueryRow(t.Context(), `select expires_at <> 'infinity'::timestamptz and expires_at > now() from oauth_session_bindings where session = $1`,
		session).Scan(&released); err != nil || !released {
		t.Fatalf("%s %s has a finite, live expiry = %t (%v), want true: the pass did not run", when, session, released, err)
	}
}

// TestAReservationPassWaitingOnARegistrationKeepsThePilotsHold runs the reservation pass of a
// replica whose settings fix no session while the registration of the pilot's second binding
// generation, after the first one ended, holds the lock of the pilot's hold. The pass waits for
// that registration to commit. The binding is then live, so the pass leaves its hold with no
// expiry, and still gives back the name only an earlier configuration fixed.
func TestAReservationPassWaitingOnARegistrationKeepsThePilotsHold(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	ctx := t.Context()
	unfixed := holdAsAnEarlierConfiguration(t, f)
	key := newKey(t)
	if err := f.store.EndActorBinding(ctx, registerPilot(t, f, key, 1)); err != nil {
		t.Fatalf("end the first generation: %v", err)
	}
	pilotHasFixedHold(t, f, "after the first generation ended")
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := f.provider.RegisterActorBinding(oauthstore.WithTx(ctx, tx), registrar, pilotBinding(t, key, 2)); err != nil {
		t.Fatalf("register the second generation: %v", err)
	}
	passed := make(chan error, 1)
	go func() {
		_, err := f.store.ReserveSessions(ctx, map[string]string{})
		passed <- err
	}()
	testwait.UntilBeforeAnswer(t, "the reservation pass waits on the registration's lock", "the reservation pass", passed, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, tx.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-passed; err != nil {
		t.Fatalf("the reservation pass: %v", err)
	}
	if live, err := f.store.ActorBindingForSession(ctx, pilotSession); err != nil || live.Generation != 2 {
		t.Fatalf("the pilot's live binding generation = %d (%v), want 2", live.Generation, err)
	}
	expectReleased(t, f, unfixed, "after the reservation pass")
	pilotHasFixedHold(t, f, "after the reservation pass that waited on the second generation's registration")
}

// TestAReplicaWithoutThePilotSettingsRefusesAPaneUnderThePilotsName: a replica whose settings do
// not name the pilot reads the pilot's hold but cannot tell whom the pilot acts for. It refuses
// another person's pane registration under the pilot's session name as held, and writes no row.
func TestAReplicaWithoutThePilotSettingsRefusesAPaneUnderThePilotsName(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: otherProject, Person: otherPerson}})
	registerPilot(t, f, newKey(t), 1)
	replica := f.withoutPilot(t, func(c *oauth.Config) { listsPaneRegistrars(c, otherAccount) })
	refusesPaneUnderThePilotsName(t, f, registerPaneUnderThePilotsName(t, replica), google.Principal(signInMachine), "on the replica")
	pilotHasFixedHold(t, f, "after the replica refused the pane")
}

// paneRegistration is the answer of a pane's registration.
type paneRegistration struct {
	stored oauthstore.PaneSessionRegistration
	err    error
}

// registerPaneUnderThePilotsName is the registration of another person's pane under the pilot's
// session through replica, a broker whose settings list otherAccount as a pane registrar.
func registerPaneUnderThePilotsName(t *testing.T, replica *fixture) paneRegistration {
	t.Helper()
	stored, err := replica.provider.RegisterPaneSession(t.Context(), kubernetes.Principal(otherAccount), pilotSession, thumbprint(t, newKey(t)), 1)
	return paneRegistration{stored, err}
}

// refusesPaneUnderThePilotsName checks that got, a registration of another person's pane under
// the pilot's session, was refused as held by holder, whose person the broker cannot tell, and
// that no pane row of the name exists.
func refusesPaneUnderThePilotsName(t *testing.T, f *signInFixture, got paneRegistration, holder, when string) {
	t.Helper()
	var held *oauthstore.PaneSessionHeldError
	if !errors.As(got.err, &held) || !held.Bound || held.Person != "" || held.Holder != holder {
		t.Fatalf("%s's pane registration of the pilot's session %s = %+v, %v; want *oauthstore.PaneSessionHeldError, Bound, naming %q and no person",
			kubernetes.Principal(otherAccount), when, got.stored, got.err, holder)
	}
	var rows int
	if err := f.pool.QueryRow(t.Context(), `select (select count(*) from oauth_pane_sessions where session = $1) + (select count(*) from pane_session_registrars where session_name = $1)`,
		pilotSession).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the refused registration %s left %d pane rows of %s (%v), want none", when, rows, pilotSession, err)
	}
}

// TestAPaneRegistrationWaitingOnThePilotsRegistrationIsRefused registers another person's pane
// under the pilot's session on a replica whose settings do not name the pilot, while the pilot's
// first registration, which no hold of the name preceded, has not committed. The pane's write
// waits on that registration's lock of the name's hold, then reads the hold it committed, cannot
// tell whom its holder acts for, and refuses the pane, writing no row. A replica that reads the
// hold before its write's transaction reads none there and answers the pane before the
// registration commits.
func TestAPaneRegistrationWaitingOnThePilotsRegistrationIsRefused(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: otherProject, Person: otherPerson}})
	replica := f.withoutPilot(t, func(c *oauth.Config) { listsPaneRegistrars(c, otherAccount) })
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := f.provider.RegisterActorBinding(oauthstore.WithTx(ctx, tx), registrar, pilotBinding(t, newKey(t), 1)); err != nil {
		t.Fatalf("register the pilot: %v", err)
	}
	key := thumbprint(t, newKey(t))
	answered := make(chan paneRegistration, 1)
	go func() {
		stored, err := replica.provider.RegisterPaneSession(ctx, kubernetes.Principal(otherAccount), pilotSession, key, 1)
		answered <- paneRegistration{stored, err}
	}()
	testwait.UntilBeforeAnswer(t, "the pane registration waits on the pilot's registration", "the pane registration", answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, tx.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refusesPaneUnderThePilotsName(t, f, <-answered, google.Principal(signInMachine), "that waited on the pilot's registration")
	pilotHasFixedHold(t, f, "after the replica refused the pane")
}

// TestAReplicaRefusesAPaneUnderALiveBindingsHoldWhateverItsExpiry gives the hold of the pilot's
// live binding an expiry 90 days on, as the reservation pass of a broker from before the rule
// that keeps it left it, or one that has passed, or sweeps it. A replica whose settings do not
// name the pilot still refuses another person's pane registration under the pilot's session,
// since a live actor binding holds the name, and writes no row; a rule that refuses only a hold
// with no expiry lets it through. The replica's own reservation pass then gives the live hold no
// expiry again, and leaves the lapsed and the swept ones alone.
func TestAReplicaRefusesAPaneUnderALiveBindingsHoldWhateverItsExpiry(t *testing.T) {
	t.Parallel()
	pilot := google.Principal(signInMachine)
	for _, row := range []struct {
		name, change, holder string
		restored             bool
	}{
		{"an expiry 90 days on", `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, pilot, true},
		{"an expiry that has passed", `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilot, false},
		{"a hold the sweep deleted", `delete from oauth_session_bindings where session = $1`, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: otherProject, Person: otherPerson}})
			registerPilot(t, f, newKey(t), 1)
			if changed, err := f.pool.Exec(t.Context(), row.change, pilotSession); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("give the pilot's hold %s: %d rows, %v; want 1", row.name, changed.RowsAffected(), err)
			}
			replica := f.withoutPilot(t, func(c *oauth.Config) { listsPaneRegistrars(c, otherAccount) })
			refusesPaneUnderThePilotsName(t, f, registerPaneUnderThePilotsName(t, replica), row.holder, "on the replica, with "+row.name)
			status, _, body := replica.post(t, "/token", exchangeForm("unregistered", oauthwire.SubjectTokenTypePaneSession, "unregistered-pane"), newKey(t))
			if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
				t.Fatalf("the replica's unregistered pane trade, to run its reservation pass = %d %v, want 400 invalid_grant", status, body)
			}
			if row.restored {
				pilotHasFixedHold(t, f, "after the replica's reservation pass")
				return
			}
			var live int
			if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_session_bindings where session = $1 and expires_at > now()`, pilotSession).Scan(&live); err != nil || live != 0 {
				t.Fatalf("after the replica's reservation pass, %d live holds of %s (%v), want none", live, pilotSession, err)
			}
		})
	}
}

// reservationPassOf runs broker's reservation pass, by a trade of a name no registration holds,
// which the broker refuses after the pass.
func reservationPassOf(t *testing.T, broker *fixture, when string) {
	t.Helper()
	status, _, body := broker.post(t, "/token", exchangeForm("unregistered", oauthwire.SubjectTokenTypePaneSession, "unregistered-pane"), newKey(t))
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("%s: the trade that runs the reservation pass = %d %v, want 400 invalid_grant", when, status, body)
	}
}

// holdOf answers the principal that holds session and whether its hold has a live expiry.
func holdOf(t *testing.T, f *signInFixture, session string) (string, bool) {
	t.Helper()
	var holder string
	var live bool
	if err := f.pool.QueryRow(t.Context(), `select principal, isfinite(expires_at) and expires_at > now()
		from oauth_session_bindings where session = $1`, session).Scan(&holder, &live); err != nil {
		t.Fatalf("read the hold of %s: %v", session, err)
	}
	return holder, live
}

// tradeThePilotsNameThrough trades a Google token of machine for the pilot's session through a
// broker whose settings do not name the pilot, as a replica a rollout has not reached runs, while
// the pilot's hold has lapsed. This release refuses such a trade, since the pilot's binding is
// live and names another holder; it answers the refusal for its caller to read.
func tradeThePilotsNameThrough(t *testing.T, f *signInFixture, machine, fleet string) (int, map[string]any) {
	t.Helper()
	config, identities := f.config, f.identities
	identities.machines = []google.GoogleEntry{{Account: machine, Service: fleet}}
	config.Registry, config.ActorPilot = identities.registry(t), nil
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	trading := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
	form := exchangeForm(f.machineToken(t, machine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	status, _, body := trading.post(t, "/token", form, newKey(t))
	return status, body
}

// TestAPassLeavesTheHoldAnotherPrincipalTookFromTheBindingsName gives the pilot's hold an expiry,
// as the pass of a broker from before the rule that keeps it left it, and lets it lapse. Another
// machine's trade through a broker whose settings do not name the pilot is refused now, since the
// binding is live and names the pilot, so the hold it took is written here as a release before
// this one left it. The pilot's binding is still live, so a pass must not read the binding as
// that hold's registration and make the machine's hold permanent: the hold the registration took
// is the one it names (migration 0077).
func TestAPassLeavesTheHoldAnotherPrincipalTookFromTheBindingsName(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	binding := registerPilot(t, f, newKey(t), 1)
	lapsePilotHold(t, f, "before another machine trades the name")
	if status, body := tradeThePilotsNameThrough(t, f, secondMachine, secondFleet); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("the other machine's trade of the pilot's lapsed name = %d %v; want 400 invalid_grant while the binding is live", status, body)
	}
	claimant := google.Principal(secondMachine)
	if taken, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set principal = $2, expires_at = now() + interval '1 hour' where session = $1`,
		pilotSession, claimant); err != nil || taken.RowsAffected() != 1 {
		t.Fatalf("hand the hold to the other machine, as a release before this one let it: %d rows, %v", taken.RowsAffected(), err)
	}
	if holder, live := holdOf(t, f, pilotSession); holder != claimant || !live {
		t.Fatalf("after the trade, %s is held by %q with a live expiry = %t; want %q with one", pilotSession, holder, live, claimant)
	}
	replica := f.withoutPilot(t, func(*oauth.Config) {})
	unfixed := holdAsAnEarlierConfiguration(t, f)
	reservationPassOf(t, replica, "with another machine holding the pilot's name")
	expectReleased(t, f, unfixed, "after the replica's reservation pass")
	if live, err := f.store.ActorBindingForSession(t.Context(), pilotSession); err != nil || live.ID != binding.ID {
		t.Fatalf("the pilot's binding after the pass = %+v (%v); want %s, still live", live, err, binding.ID)
	}
	if holder, live := holdOf(t, f, pilotSession); holder != claimant || !live {
		t.Fatalf("after the pass, %s is held by %q with a live expiry = %t; want %q with one", pilotSession, holder, live, claimant)
	}
}

// TestARegistrationNamesTheHolderOfAHoldAnEarlierBuildTook takes the holder off the pilot's
// binding and gives its hold an expiry, as a build from before migration 0077 registered it and
// an older pass left it. No pass gives that hold back its lack of an expiry, since the row names
// no holder. The pilot's own broker registers the same generation and key again, an exact retry,
// which names the holder and holds the name with no expiry; the pass of a replica that starts
// after it, which each broker runs once (oauth.Provider.reserveSessions), then leaves it alone.
func TestARegistrationNamesTheHolderOfAHoldAnEarlierBuildTook(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	registerPilot(t, f, key, 1)
	pilot := google.Principal(signInMachine)
	earlier, err := f.pool.Exec(t.Context(), `update oauth_actor_bindings set holder = null where session = $1`, pilotSession)
	if err != nil || earlier.RowsAffected() != 1 {
		t.Fatalf("take the holder off the binding, as a build before migration 0077 wrote it: %d rows, %v", earlier.RowsAffected(), err)
	}
	aged, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, pilotSession)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("give the pilot's hold the expiry an older pass left: %d rows, %v", aged.RowsAffected(), err)
	}
	replica := f.withoutPilot(t, func(*oauth.Config) {})
	reservationPassOf(t, replica, "with the binding naming no holder")
	if holder, live := holdOf(t, f, pilotSession); holder != pilot || !live {
		t.Fatalf("after the pass, %s is held by %q with a live expiry = %t; want %q with one, which no pass restores", pilotSession, holder, live, pilot)
	}
	registerPilot(t, f, key, 1)
	pilotHasFixedHold(t, f, "after the registration of the same generation and key again")
	reservationPassOf(t, f.withoutPilot(t, func(*oauth.Config) {}), "on a replica that has not run its pass, after the registration named the holder")
	pilotHasFixedHold(t, f, "after the pass of a replica that started later")
}

// TestTheSweepKeepsAHoldRegisteredWhileItWaits waits until the sweep tries to delete a claim
// while the transaction that makes it permanent still holds its lock.
func TestTheSweepKeepsAHoldRegisteredWhileItWaits(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: project, Person: person}})
	ctx := t.Context()
	f.registers(t, otherAccount, "other-pod", pilotSession)
	// Finish the provider's one-time reservation pass before the race, so no subsequent
	// exchange can restore the hold the sweep is supposed to leave in place.
	key := newKey(t)
	status, body := f.exchange(t, exchangeForm("unregistered", oauthwire.SubjectTokenTypePaneSession, "unregistered-pane"), key)
	expectTrade(t, "unregistered pane", status, body, http.StatusBadRequest, "invalid_grant", "")
	aged, err := f.pool.Exec(ctx, `update oauth_session_bindings set principal = $1, expires_at = now() - interval '1 second' where session = $2`,
		kubernetes.Principal(otherAccount), pilotSession)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("replace the pilot hold with a lapsed claim: %d rows, %v; want 1", aged.RowsAffected(), err)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := f.provider.RegisterActorBinding(oauthstore.WithTx(ctx, tx), registrar, pilotBinding(t, key, 1)); err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() { swept <- f.store.Sweep(ctx) }()
	testwait.UntilBeforeAnswer(t, "the sweep waits on the registration's lock", "the sweep", swept, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, tx.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	pilotHasFixedHold(t, f, "after the sweep")
	form := exchangeForm(f.podTokenOf(t, otherAccount, "other-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession)
	if status, body := f.exchange(t, form, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Errorf("another account's trade after the sweep = %d %v; want 400 invalid_grant and no access token", status, body)
	}
}

// TestTheRegistrationWarnsOfTheHolderAConcurrentTradeRevived checks the warning when a claim
// goes from lapsed to live while registration waits for its lock.
//
//nolint:paralleltest // It captures the process's default logger.
func TestTheRegistrationWarnsOfTheHolderAConcurrentTradeRevived(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := pilotFixture(t)
	ctx := t.Context()
	revived := kubernetes.Principal(otherAccount)
	if _, err := f.store.BindSession(ctx, pilotSession, revived, false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilotSession); err != nil {
		t.Fatal(err)
	}
	trade, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = trade.Rollback(ctx) }()
	if _, err := trade.Exec(ctx, `select 1 from oauth_session_bindings where session = $1 for update`, pilotSession); err != nil {
		t.Fatal(err)
	}
	binding := pilotBinding(t, newKey(t), 1)
	registered := make(chan error, 1)
	go func() {
		_, err := f.provider.RegisterActorBinding(ctx, registrar, binding)
		registered <- err
	}()
	testwait.UntilBeforeAnswer(t, "registration waits on the claim's lock", "registration", registered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, trade.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
	if _, err := trade.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '1 hour' where session = $1`, pilotSession); err != nil {
		t.Fatal(err)
	}
	if err := trade.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	var from []string
	for _, record := range capture.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		fields := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			fields[a.Key] = a.Value.String()
			return true
		})
		if fields["session"] == pilotSession && fields["generation"] == "1" {
			from = append(from, fields["from"])
		}
	}
	if !slices.Equal(from, []string{revived}) {
		t.Errorf("the registration's warnings for %s named holders %q, want one naming %s", pilotSession, from, revived)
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
	lapsePilotHold(t, f, "before the generation 2 registration")
	registerPilot(t, f, key, 2)
	pilotHasFixedHold(t, f, "after the generation 2 registration, before its first exchange")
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
	lapsePilotHold(t, f, "before the generation 2 registration")
	next := registerPilot(t, f, key, 2)
	pilotHasFixedHold(t, f, "after the generation 2 registration, before its first exchange")
	if next.ID == b.ID {
		t.Fatal("a new generation reused the old binding ID")
	}
	status, body = f.exchange(t, form, key)
	token := check(status, body, 2)
	if status, _, body := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renewal at the ended generation 1's URL while generation 2 is live = %d %v, want 400", status, body)
	}
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	if answer := f.introspected(t, token); !answer.Active || answer.BindingGeneration != 2 {
		t.Fatalf("ending generation 1 touched the newer token: %+v", answer)
	}
}

// TestPilotRenewalWaitingOnAnEndIsRefused and TestPilotIssuanceWaitingOnAnEndIsRefused hold the
// binding's row in an end that has not committed, so the first, unlocked read still finds the
// binding live and only the mint's locking read sees the end.
func TestPilotRenewalWaitingOnAnEndIsRefused(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	status, body := f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	accessTokenOf(t, status, body)
	status, body = waitingOnAnEnd(t, f, b, "/actor-bindings/"+b.ID+"/renew", nil, key)
	expectTrade(t, "the renewal that waited on an end", status, body, http.StatusBadRequest, "invalid_grant", "")
}

func TestPilotIssuanceWaitingOnAnEndIsRefused(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := waitingOnAnEnd(t, f, b, "/token", form, key)
	expectTrade(t, "the issuance that waited on an end", status, body, http.StatusBadRequest, "invalid_grant", "")
}

// waitingOnAnEnd posts form to path while an end of b that has not committed holds b's row, waits
// until the request waits on that lock, commits the end, and answers the request's reply.
func waitingOnAnEnd(t *testing.T, f *signInFixture, b oauthstore.ActorBinding, path string, form url.Values, key *ecdsa.PrivateKey) (int, map[string]any) {
	t.Helper()
	end, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = end.Rollback(t.Context()) }()
	if _, err := end.Exec(t.Context(), `update oauth_actor_bindings set ended_at = now() where id = $1`, b.ID); err != nil {
		t.Fatalf("the end's write: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, f.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpopProof(t, key, f.url+path))
	type answer struct {
		status int
		body   map[string]any
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		var body map[string]any
		err = json.NewDecoder(resp.Body).Decode(&body)
		answered <- answer{resp.StatusCode, body, err}
	}()
	testwait.UntilBeforeAnswer(t, "the request waits on the end's lock", "the request to "+path, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, f.pool, end.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
	if err := end.Commit(t.Context()); err != nil {
		t.Fatalf("commit the end: %v", err)
	}
	got := <-answered
	if got.err != nil {
		t.Fatalf("the request to %s: %v", path, got.err)
	}
	return got.status, got.body
}

// TestAnotherAccountsFixedTradeTakesNoNameALiveBindingHolds configures a replica to fix the
// pilot's session for another Google account, as a rollout that moves the name does, while the
// pilot's actor binding is live and its hold has lapsed. The replica's reservation pass leaves
// the hold alone, and the other account's own trade of the name must be refused too: a name a
// live registration holds is not the settings' to take. A later pass of a replica with neither
// account leaves the hold as it is.
func TestAnotherAccountsFixedTradeTakesNoNameALiveBindingHolds(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	actor := registerPilot(t, f, newKey(t), 1)
	lapsePilotHold(t, f, "before configuring the name for the other account")
	pilot := google.Principal(signInMachine)

	config, identities := f.config, f.identities
	identities.machines = []google.GoogleEntry{{Account: secondMachine, Service: secondFleet, Session: pilotSession}}
	config.Registry, config.ActorPilot = identities.registry(t), nil
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	replica := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
	unfixed := holdAsAnEarlierConfiguration(t, f)
	reservationPassOf(t, replica, "on the replica fixing the name for a different account")
	expectReleased(t, f, unfixed, "after the different account's reservation pass")

	read := func(when string) (string, bool) {
		t.Helper()
		var holder string
		var forever bool
		if err := f.pool.QueryRow(t.Context(), `select principal, expires_at = 'infinity'::timestamptz
			from oauth_session_bindings where session = $1`, pilotSession).Scan(&holder, &forever); err != nil {
			t.Fatalf("%s: read the hold: %v", when, err)
		}
		return holder, forever
	}
	if holder, forever := read("after reservation"); holder != pilot || forever {
		t.Fatalf("reservation pass gave holder=%q, infinite=%t; want the lapsed pilot hold", holder, forever)
	}
	t.Log("the replica's first reservation pass left the pilot's lapsed hold in place")

	form := exchangeForm(f.machineToken(t, secondMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	status, _, body := replica.post(t, "/token", form, newKey(t))
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Errorf("the other account's trade of the name its settings fix = %d %v; want 400 invalid_grant while the pilot's binding is live", status, body)
	}
	if live, err := f.store.ActorBindingForSession(t.Context(), pilotSession); err != nil || live.ID != actor.ID {
		t.Fatalf("the original actor binding is no longer live: %+v, %v", live, err)
	}
	if holder, forever := read("after the other account's trade"); holder != pilot || forever {
		t.Errorf("after the trade the hold is holder=%q, infinite=%t; want the pilot's lapsed hold", holder, forever)
	}

	fresh := f.withoutPilot(t, func(*oauth.Config) {})
	reservationPassOf(t, fresh, "on a fresh replica omitting both accounts")
	if holder, forever := read("after the omitting reservation pass"); holder != pilot || forever {
		t.Errorf("after the omitting pass the hold is holder=%q, infinite=%t; want the pilot's lapsed hold", holder, forever)
	}
}

// TestThePilotTakesItsOwnLegacyNameAfterItsPassLeavesTheHold takes the holder off the pilot's
// binding, as a release before migration 0077 wrote it, and lapses its hold. The pilot's own
// broker leaves the hold in its pass, since the binding names no holder, and its trade with the
// registered key still takes the name with no expiry: the hold names the pilot's own account, and
// a claim of the account a hold already names keeps it, where no other identity may take it.
func TestThePilotTakesItsOwnLegacyNameAfterItsPassLeavesTheHold(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	actor := registerPilot(t, f, key, 1)
	if changed, err := f.pool.Exec(t.Context(), `update oauth_actor_bindings set holder = null where id = $1`, actor.ID); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model a binding registered by the earlier release: %d rows, %v", changed.RowsAffected(), err)
	}
	lapsePilotHold(t, f, "before the pilot's own first reservation pass")
	reservationPassOf(t, f.fixture, "on the configured pilot's broker with a legacy binding")
	var lapsed bool
	if err := f.pool.QueryRow(t.Context(), `select expires_at <= now() from oauth_session_bindings where session = $1`, pilotSession).Scan(&lapsed); err != nil || !lapsed {
		t.Fatalf("after its own configured pass, the legacy hold is lapsed=%t, %v; want a lapsed hold", lapsed, err)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	pilotHasFixedHold(t, f, "after the legacy pilot's valid bootstrap")
}

// TestARetryThroughAReplicaOfAnotherPilotAccountKeepsTheFirstAccountsName registers the pilot and
// then retries that registration — the same registrar, actor, generation, key and grant — through
// a replica whose settings name another pilot account, as a rollout that moves the name runs. A
// registration records the holder from the settings of the broker that runs it, so this retry is
// the one path that could re-point a live binding's holder and hold the name for the other
// account. It is refused, and the binding and its hold both still name the first account: a
// setting that moves the name takes effect only after the pilot's binding ends.
func TestARetryThroughAReplicaOfAnotherPilotAccountKeepsTheFirstAccountsName(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	registerPilot(t, f, key, 1)
	changed := f.reconfigured(t, func(pilot *exchange.ActorPilot, _ *oauth.ExchangeConfig) {
		pilot.Account, pilot.Subject = secondMachine, "110"+secondMachine
	})
	if _, err := changed.provider.RegisterActorBinding(t.Context(), registrar, pilotBinding(t, key, 1)); !errors.Is(err, oauthstore.ErrSessionHeld) {
		t.Fatalf("the retry through a replica of another pilot account = %v; want ErrSessionHeld", err)
	}
	var holder, principal string
	if err := f.pool.QueryRow(t.Context(), `select coalesce(actor.holder, ''), hold.principal from oauth_actor_bindings actor
		join oauth_session_bindings hold on hold.session = actor.session
		where actor.session = $1 and actor.ended_at is null`, pilotSession).Scan(&holder, &principal); err != nil {
		t.Fatalf("read the binding and its hold after the retry: %v", err)
	}
	if want := google.Principal(signInMachine); holder != want || principal != want {
		t.Fatalf("after the retry the binding names %q and the name is held by %q; want %s in both", holder, principal, want)
	}
}
