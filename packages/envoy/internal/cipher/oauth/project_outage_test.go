package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const keptAnswerAge = 2 * time.Hour

type namedProjectTrade struct {
	*exchangeFixture
	dispatch        *holdDispatch
	scope           string
	unseen          string
	trade           func(t *testing.T) (int, map[string]any)
	learnPersonOnly func(t *testing.T)
}

type namedProjectEntry struct {
	name  string
	start func(t *testing.T, d *holdDispatch) namedProjectTrade
}

var namedProjectEntries = []namedProjectEntry{
	{name: "pod-entry-naming-a-project", start: func(t *testing.T, d *holdDispatch) namedProjectTrade {
		f, key := newExchangeFixture(t, d.configure), newKey(t)
		f.registers(t, account, "pod-uid-1", "implementer-g1")
		return namedProjectTrade{
			exchangeFixture: f, dispatch: d, scope: oauthwire.ProjectScopeNamed,
			unseen: "its entry names the project " + project + ", which its person " + person + " cannot see",
			trade: func(t *testing.T) (int, map[string]any) {
				t.Helper()
				return f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
			},
			learnPersonOnly: func(t *testing.T) {
				readMemberKind(t, d.access, person, projectaccess.MemberFull)
			},
		}
	}},
	{name: "machine-login-naming-a-project", start: func(t *testing.T, d *holdDispatch) namedProjectTrade {
		f, key := newExchangeFixture(t, d.configure), newKey(t)
		machine := f.devBoxToken(t, key, person)
		form := func() url.Values { return exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox") }
		return namedProjectTrade{
			exchangeFixture: f, dispatch: d, scope: oauthwire.ProjectScopePerson,
			unseen: "The token names a project its person cannot see: " + project + ".",
			trade: func(t *testing.T) (int, map[string]any) {
				t.Helper()
				return f.exchange(t, withProjects(form(), project), key)
			},
			learnPersonOnly: func(t *testing.T) {
				t.Helper()
				status, body := f.exchange(t, form(), key)
				if status != http.StatusOK || body["access_token"] == nil {
					t.Fatalf("the machine login's trade naming no project while Dispatch answers = %d %v; want a token", status, body["error"])
				}
			},
		}
	}},
}

func publicProjectRows() map[string]projectaccesstest.Row {
	return map[string]projectaccesstest.Row{project: {Visibility: projectaccess.VisibilityPublic, Owner: otherPerson}}
}

func newNamedProjectTrade(t *testing.T, entry namedProjectEntry, rows map[string]projectaccesstest.Row, kind string) namedProjectTrade {
	t.Helper()
	d := newHoldDispatch(t, rows)
	d.standIn.SetMemberKind(person, kind)
	readMemberKind(t, d.access, person, kind)
	return entry.start(t, d)
}

func readMemberKind(t *testing.T, access *projectaccess.Client, login, want string) {
	t.Helper()
	if kind, err := access.MemberKind(t.Context(), login); err != nil || kind != want {
		t.Fatalf("MemberKind(%s) while Dispatch answers = %q, %v; want %q", login, kind, err, want)
	}
}

func (nt namedProjectTrade) learn(t *testing.T, want int) {
	t.Helper()
	status, body := nt.trade(t)
	if status != want {
		description, _ := body["error_description"].(string)
		t.Fatalf("the trade while Dispatch answers = %d %v %q; want %d", status, body["error"], description, want)
	}
}

func (nt namedProjectTrade) requireKept(t *testing.T, visibility string, visible bool, kind string) {
	t.Helper()
	d := nt.dispatch
	if err := d.access.AwaitKept(t.Context()); err != nil {
		t.Fatalf("await the broker's writes of Dispatch's answers: %v", err)
	}
	standing, found, err := d.store.KeptProjectStanding(t.Context(), person, project)
	switch {
	case err != nil:
		t.Fatalf("read the answer kept for %s and %s: %v", person, project, err)
	case visibility == "" && found:
		t.Fatalf("the broker kept %+v for %s and %s before the outage; want nothing kept", standing, person, project)
	case visibility != "" && (!found || standing.Visibility != visibility || standing.Visible != visible):
		t.Fatalf("the broker kept %+v (found %t) for %s and %s before the outage; want %q with visible %t", standing, found, person, project, visibility, visible)
	}
	member, found, err := d.store.KeptMemberKind(t.Context(), person)
	if err != nil || !found || member.Kind != kind {
		t.Fatalf("the broker kept the member kind %+v (found %t, %v) for %s before the outage; want %q", member, found, err, person, kind)
	}
}

func (nt namedProjectTrade) outage() {
	nt.dispatch.standIn.SetDown(true)
	nt.dispatch.ahead.Add(int64(keptAnswerAge))
}

func (nt namedProjectTrade) requireServed(t *testing.T, what string, status int, body map[string]any) {
	t.Helper()
	token, _ := body["access_token"].(string)
	if status != http.StatusOK || token == "" {
		description, _ := body["error_description"].(string)
		t.Fatalf("%s = %d %v %q; want 200 and a token naming %s, from Dispatch's last answers that %s is public and %s is a full member",
			what, status, body["error"], description, project, project, person)
	}
	nt.introspectsProjects(t, token, nt.scope, []string{project})
}

func (nt namedProjectTrade) refused(t *testing.T, what string, wantStatus int, code, says string) {
	t.Helper()
	before := nt.count(t, "oauth_access_tokens")
	status, body := nt.trade(t)
	expectTrade(t, what, status, body, wantStatus, code, says)
	expectNothingMinted(t, nt.exchangeFixture, what, before)
}

func TestANamedProjectIsTradedTwoHoursIntoADispatchOutageOnAKeptPublicAndAKeptFull(t *testing.T) {
	t.Parallel()
	for _, entry := range namedProjectEntries {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			nt := newNamedProjectTrade(t, entry, publicProjectRows(), projectaccess.MemberFull)
			nt.learn(t, http.StatusOK)
			nt.requireKept(t, projectaccess.VisibilityPublic, true, projectaccess.MemberFull)
			nt.outage()
			status, body := nt.trade(t)
			nt.requireServed(t, "the trade two hours into the Dispatch outage", status, body)
		})
	}
}

func TestAnActingMachineUsesItsOwnSavedPublicProjectTwoHoursIntoADispatchOutage(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	d := newHoldDispatch(t, publicProjectRows(), person, otherPerson)
	f := newSignInFixtureWith(t, d.configure,
		listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet, Person: otherPerson, Project: project}))

	readMemberKind(t, d.access, otherPerson, projectaccess.MemberFull)

	status, body := machineTrade(t, f, signInMachine, session)
	accessTokenOf(t, status, body)
	status, body = personTrade(t, f, person, signInMachine, session)
	accessTokenOf(t, status, body)
	if err := d.access.AwaitKept(t.Context()); err != nil {
		t.Fatalf("await the broker's writes of Dispatch's answers: %v", err)
	}
	standing, found, err := d.store.KeptProjectStanding(t.Context(), otherPerson, project)
	if err != nil || !found || standing.Visibility != projectaccess.VisibilityPublic || !standing.Visible || standing.AskedAt.IsZero() {
		t.Fatalf("the machine entry's saved project = %+v (found %t, %v); want dated, public and visible", standing, found, err)
	}
	member, found, err := d.store.KeptMemberKind(t.Context(), otherPerson)
	if err != nil || !found || member.Kind != projectaccess.MemberFull || member.AsOf.IsZero() {
		t.Fatalf("the machine entry's saved member kind = %+v (found %t, %v); want dated and full", member, found, err)
	}

	d.standIn.SetDown(true)
	d.ahead.Add(int64(keptAnswerAge))
	status, body = personTrade(t, f, person, signInMachine, session)
	if status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("the person signing in through the machine during the outage got %d %v %q; want 200 and a token",
			status, body["error"], body["error_description"])
	}
	expiresWithin(t, f, "the token admitted by the acting machine during the outage", accessTokenOf(t, status, body), 5*time.Minute)
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Errorf("the session is held by %q; want the acting machine %q", holder, google.Principal(signInMachine))
	}
}

func TestANamedProjectIsRefusedTwoHoursIntoADispatchOutageWithoutAKeptPublicAndAKeptFull(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		rows       map[string]projectaccesstest.Row
		kind       string
		held       bool
		before     int
		visibility string
		visible    bool
	}{
		{
			name: "a-private-project-its-person-saw", kind: projectaccess.MemberFull, before: http.StatusOK,
			rows:       map[string]projectaccesstest.Row{project: {Visibility: projectaccess.VisibilityPrivate, Owner: person}},
			visibility: projectaccess.VisibilityPrivate, visible: true,
		},
		{
			name: "a-private-project-hidden-from-its-person", kind: projectaccess.MemberFull, before: http.StatusBadRequest,
			rows:       map[string]projectaccesstest.Row{project: {Visibility: projectaccess.VisibilityPrivate, Owner: otherPerson}},
			visibility: projectaccess.VisibilityPrivate, visible: false,
		},
		{
			name: "a-limited-person", kind: projectaccess.MemberRestricted, before: http.StatusOK,
			rows:       map[string]projectaccesstest.Row{project: {Visibility: projectaccess.VisibilityPublic, Owner: otherPerson, Listed: []string{person}}},
			visibility: projectaccess.VisibilityPublic, visible: true,
		},
		{
			name: "a-held-person", kind: projectaccess.MemberFull, held: true, before: http.StatusOK,
			rows: publicProjectRows(), visibility: projectaccess.VisibilityPublic, visible: true,
		},
		{name: "a-project-never-asked-about", kind: projectaccess.MemberFull, rows: publicProjectRows()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, entry := range namedProjectEntries {
				t.Run(entry.name, func(t *testing.T) {
					t.Parallel()
					nt := newNamedProjectTrade(t, entry, row.rows, row.kind)
					if row.before == 0 {
						nt.learnPersonOnly(t)
					} else {
						nt.learn(t, row.before)
					}
					nt.requireKept(t, row.visibility, row.visible, row.kind)
					if row.held {
						nt.dispatch.hold(person)
						nt.refused(t, "the held person's trade while Dispatch answers", http.StatusBadRequest, oauthwire.MembershipHeld, heldWords)
					}
					nt.outage()
					nt.refused(t, "the trade two hours into the Dispatch outage", http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
					if row.held {
						nt.dispatch.standIn.SetHeld(person, false)
						status, body := nt.trade(t)
						nt.requireServed(t, "the released person's trade during the same outage", status, body)
					}
				})
			}
		})
	}
	for _, row := range []struct {
		name string
		age  time.Duration
	}{
		{name: "a-registered-session-delegation-at-two-hours", age: 2 * time.Hour},
		{name: "a-registered-session-delegation-at-30-minutes", age: 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireDelegationRefusedDuringOutage(t, row.age)
		})
	}
}

func requireDelegationRefusedDuringOutage(t *testing.T, age time.Duration) {
	t.Helper()
	const project, person = ciphertest.DelegationProject, ciphertest.DelegationPerson
	dispatch := projectaccesstest.NewServer(t,
		map[string]projectaccesstest.Row{project: {Visibility: "public", Owner: ciphertest.DelegationDaemonPerson}},
		map[string]string{person: "full", ciphertest.DelegationDaemonPerson: "full"})
	clock := clocktest.New(time.Now())
	rig := ciphertest.NewDelegationRig(t, ciphertest.WithPatientDispatchAccess(t, dispatch.URL, dispatch.Account, clock.Now))
	if got := rig.Response; got.Status != http.StatusOK || got.AccessToken == "" {
		t.Fatalf("registered-session delegation while Dispatch answers = %d %s; want 200 and an access token", got.Status, got.Body)
	}
	st := rig.Broker.Store
	saved, found, err := st.KeptProjectStanding(t.Context(), person, project)
	if err != nil || !found || saved.Visibility != "public" || !saved.Visible || saved.AskedAt.IsZero() {
		t.Fatalf("kept project %s for %s = %+v (found %t, %v); want a dated public, visible answer", project, person, saved, found, err)
	}
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	access.Keep(st, nil, nil)
	readMemberKind(t, access, person, projectaccess.MemberFull)
	if err := access.AwaitKept(t.Context()); err != nil {
		t.Fatalf("await the delegation subject's kept member kind: %v", err)
	}
	member, found, err := st.KeptMemberKind(t.Context(), person)
	if err != nil || !found || member.Kind != projectaccess.MemberFull || member.AsOf.IsZero() {
		t.Fatalf("the delegation subject's kept member kind = %+v (found %t, %v); want dated and full", member, found, err)
	}

	dispatch.SetDown(true)
	clock.Set(saved.AskedAt.Add(age))
	var before int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from oauth_access_tokens`).Scan(&before); err != nil {
		t.Fatalf("count access tokens before the outage trade: %v", err)
	}
	got := rig.Trade(t, rig.Subject.Session)
	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatalf("decode the delegation's outage response: %v", err)
	}
	expectTrade(t, "registered-session delegation "+age.String()+" after the kept answer", got.Status, body,
		http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
	var after int
	if err := st.Pool.QueryRow(t.Context(), `select count(*) from oauth_access_tokens`).Scan(&after); err != nil {
		t.Fatalf("count access tokens after the outage trade: %v", err)
	}
	if after != before {
		t.Errorf("delegation left %d access tokens; want the %d before the trade", after, before)
	}
}

func TestALaterKeptAnswerEndsTheOutageTradeOfANamedProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		later func(t *testing.T, d *holdDispatch)
	}{
		{name: "another-copy-of-the-broker-reads-the-project-private", later: func(t *testing.T, d *holdDispatch) {
			t.Helper()
			stillAnswering := projectaccesstest.NewServer(t,
				map[string]projectaccesstest.Row{project: {Visibility: projectaccess.VisibilityPrivate, Owner: otherPerson}},
				map[string]string{person: projectaccess.MemberFull})
			other := projectaccess.New(stillAnswering.URL, stillAnswering.Account, nil)
			other.UseClock(d.now)
			other.Keep(d.store, nil, nil)
			if answer, err := other.Access(t.Context(), project, person); err != nil || !answer.Private() || answer.Visible {
				t.Fatalf("the other copy's Access(%s, %s) = %+v, %v; want private and hidden", project, person, answer, err)
			}
		}},
		{name: "a-note-keeps-the-person-restricted", later: func(t *testing.T, d *holdDispatch) {
			t.Helper()
			member, found, err := d.store.KeptMemberKind(t.Context(), person)
			if err != nil || !found {
				t.Fatalf("KeptMemberKind(%s) = %+v (found %t, %v); want the kept full", person, member, found, err)
			}
			if err := d.store.KeepMemberKind(t.Context(), person, projectaccess.MemberRestricted, member.AsOf.Add(time.Second), 0); err != nil {
				t.Fatalf("keep %s restricted as a note does: %v", person, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, entry := range namedProjectEntries {
				t.Run(entry.name, func(t *testing.T) {
					t.Parallel()
					nt := newNamedProjectTrade(t, entry, publicProjectRows(), projectaccess.MemberFull)
					nt.learn(t, http.StatusOK)
					nt.requireKept(t, projectaccess.VisibilityPublic, true, projectaccess.MemberFull)
					nt.outage()
					status, body := nt.trade(t)
					nt.requireServed(t, "the trade two hours into the Dispatch outage, before the later answer", status, body)
					row.later(t, nt.dispatch)
					nt.refused(t, "the trade after the later answer", http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
				})
			}
		})
	}
}

func TestAnAccessLossRefusesTheNextPodTradeDuringADispatchOutage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		loss   wire.AccessLoss
		change func(*projectaccesstest.Server)
	}{
		{
			name:   "project-turned-private",
			loss:   wire.AccessLoss{Project: project},
			change: func(d *projectaccesstest.Server) { d.SetRow(project, privateFor(otherPerson)) },
		},
		{
			name:   "person-became-limited",
			loss:   wire.AccessLoss{Person: person, Limited: true},
			change: func(d *projectaccesstest.Server) { d.SetMemberKind(person, projectaccess.MemberRestricted) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newHoldDispatch(t, publicProjectRows(), person)
			f := newExchangeFixture(t, d.configure)
			d.keepsIn(f.fixture)
			key := newKey(t)
			readMemberKind(t, d.access, person, projectaccess.MemberFull)
			f.registers(t, account, "pod-uid-1", lostSession)
			form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
			f.exchanged(t, form, key)
			awaitKept(t, d)
			kept := store.Store{Pool: f.pool}
			member, found, err := kept.KeptMemberKind(t.Context(), person)
			if err != nil || !found || member.Kind != projectaccess.MemberFull || member.AsOf.IsZero() {
				t.Fatalf("the saved member kind before the loss = %+v (found %t, %v); want dated full", member, found, err)
			}
			standing, found, err := kept.KeptProjectStanding(t.Context(), person, project)
			if err != nil || !found || !standing.Visible || standing.Visibility != projectaccess.VisibilityPublic || standing.AskedAt.IsZero() {
				t.Fatalf("the saved project before the loss = %+v (found %t, %v); want dated public and visible", standing, found, err)
			}

			row.change(d.standIn)
			f.loses(t, row.loss)
			f.expectNoGoodToken(t, lostSession)
			d.standIn.SetDown(true)
			d.ahead.Add(int64(keptAnswerAge))

			before := f.count(t, "oauth_access_tokens")
			status, body := f.exchange(t, form, key)
			expectTrade(t, "the pod's next trade after the loss and Dispatch outage", status, body,
				http.StatusServiceUnavailable, "temporarily_unavailable", "whether the token's person sees the projects it names")
			expectNothingMinted(t, f, "the pod's trade after the loss", before)
		})
	}
}

func TestDispatchsAnswerOutranksTheKeptPublicOfANamedProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(d *holdDispatch)
		status int
		code   string
		says   string
	}{
		{name: "dispatch-answers-the-project-turned-private", answer: func(d *holdDispatch) {
			d.standIn.SetRow(project, projectaccesstest.Row{Visibility: projectaccess.VisibilityPrivate, Owner: otherPerson})
		}, status: http.StatusBadRequest, code: "invalid_request"},
		{name: "dispatch-refuses-the-brokers-account", answer: func(d *holdDispatch) {
			d.refuseAccount()
		}, status: http.StatusInternalServerError, code: "server_error", says: refusedAccount},
		{name: "dispatch-refuses-the-question", answer: func(d *holdDispatch) {
			d.standIn.SetAnswer(http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"refused"}`)
		}, status: http.StatusServiceUnavailable, code: "temporarily_unavailable", says: "try again"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, entry := range namedProjectEntries {
				t.Run(entry.name, func(t *testing.T) {
					t.Parallel()
					nt := newNamedProjectTrade(t, entry, publicProjectRows(), projectaccess.MemberFull)
					nt.learn(t, http.StatusOK)
					nt.requireKept(t, projectaccess.VisibilityPublic, true, projectaccess.MemberFull)
					row.answer(nt.dispatch)
					nt.dispatch.ahead.Add(int64(keptAnswerAge))
					says := row.says
					if says == "" {
						says = nt.unseen
					}
					nt.refused(t, "the trade two hours after the kept answers, while Dispatch answers", row.status, row.code, says)
				})
			}
		})
	}
}
