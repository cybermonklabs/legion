package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "example-session"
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
	if bound, _, err := f.store.PaneSessionRegistered(t.Context(), pilot, "pilot-pane"); err != nil || bound != "" {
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
		if _, err := f.store.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: row.machine, Person: person}, row.session, thumbprint(t, key), 1); err != nil {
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
