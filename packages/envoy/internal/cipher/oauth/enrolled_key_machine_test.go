package oauth_test

import (
	"crypto/ecdsa"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
)

var adasMachine = google.GoogleEntry{
	Account: "example-ada-box@example-project.iam.gserviceaccount.com", Service: "example-ada-fleet", Project: project, Person: person,
}

type boxUnderAMachine struct {
	*signInFixture
	dispatch *holdDispatch
	key      *ecdsa.PrivateKey
	session  string
}

func newBoxUnder(t *testing.T, holder google.GoogleEntry) boxUnderAMachine {
	t.Helper()
	b := boxUnderAMachine{key: newKey(t), session: "machine-session",
		dispatch: newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "public", Listed: []string{person}}}, person, otherPerson)}
	b.signInFixture = newSignInFixtureWith(t, b.configure, machinesBeside(holder))
	b.machineEnrols(t, holder, b.key, b.session)
	return b
}

func (b boxUnderAMachine) configure(c *oauth.Config) {
	b.dispatch.configure(c)
	c.Exchange.PaneRegistrars = []identity.Account{{Kind: google.Kind, Address: adasMachine.Account}}
}

func machinesBeside(holders ...google.GoogleEntry) func(*identities) {
	return listing(nil, nil, append(holders, google.GoogleEntry{Account: signInMachine, Service: signInFleet})...)
}

func (f *signInFixture) restartedWith(t *testing.T, adjust func(*oauth.Config), holders ...google.GoogleEntry) *exchangeFixture {
	t.Helper()
	return f.replicaWith(t, func(c *oauth.Config) {
		c.Exchange.MachineCredentials, c.Exchange.PersonSignIns = recordCredential, f.record
		adjust(c)
	}, machinesBeside(holders...))
}

func (b boxUnderAMachine) restarted(t *testing.T, holders ...google.GoogleEntry) *exchangeFixture {
	t.Helper()
	return b.restartedWith(t, b.configure, holders...)
}

func (b boxUnderAMachine) requireHolder(t *testing.T) {
	t.Helper()
	if got, want := b.holderOf(t, b.session), google.Principal(adasMachine.Account); got != want {
		t.Errorf("the name %s is held by %q after the box's trade, want %q still", b.session, got, want)
	}
}

func (f *fixture) requireHeld(t *testing.T, token string, want bool) {
	t.Helper()
	alone, err := f.provider.IntrospectAs(t.Context(), token, testReader)
	if err != nil || !alone.Active || alone.Held != want || alone.Person != "" {
		t.Errorf("the introspection of the box's token = %+v, %v; want it active, held %t and naming no person", alone, err, want)
	}
	batch, err := f.provider.IntrospectBatch(t.Context(), []string{token}, testReader)
	if err != nil || len(batch) != 1 {
		t.Fatalf("the batch introspection of the box's token = %+v, %v; want one answer", batch, err)
	}
	if got := batch[0]; got.Err != nil || !got.Answer.Active || got.Answer.Held != want || got.Answer.Person != "" {
		t.Errorf("the batch introspection of the box's token = %+v, %v; want it active, held %t and naming no person", got.Answer, got.Err, want)
	}
}

func requireMember(t *testing.T, body map[string]any, want any) {
	t.Helper()
	if stated, _ := body["authority"].(map[string]any); stated == nil || stated["member"] != want {
		t.Errorf("the rights of the box's token are %v, want the word member %v", body["authority"], want)
	}
}

func TestAHeldPersonsMachineLendsItsKeyToNoBox(t *testing.T) {
	t.Parallel()
	b := newBoxUnder(t, adasMachine)
	b.dispatch.hold(person)
	status, body := b.exchange(t, b.boxTrade(t, signInMachine, b.session), b.key)
	refusedTheName(t, status, body, b.session)
	b.requireHolder(t)
}

func TestAHoldReachesTheTokensUnderThePersonsMachinesName(t *testing.T) {
	t.Parallel()
	b := newBoxUnder(t, adasMachine)
	token := b.exchanged(t, b.boxTrade(t, signInMachine, b.session), b.key)
	b.requireHolder(t)
	b.requireHeld(t, token, false)
	b.dispatch.hold(person)
	b.requireHeld(t, token, true)
}

func TestABoxWaitsWhileNobodyCanTellWhetherTheMachinesPersonIsHeld(t *testing.T) {
	t.Parallel()
	b := newBoxUnder(t, adasMachine)
	b.dispatch.standIn.SetDown(true)
	b.dispatch.loseStore()
	status, body := b.exchange(t, b.boxTrade(t, signInMachine, b.session), b.key)
	refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked whether the holder of this session name is held")
	if description, _ := body["error_description"].(string); strings.Contains(description, person) {
		t.Errorf("the refusal says %q, which names the person %s", description, person)
	}
}

func TestABoxUnderAMachineOfNoPersonAsksNothingOfDispatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		holder        google.GoogleEntry
		losesItsEntry bool
		member        any
	}{
		{"an-entry-that-names-nobody", google.GoogleEntry{Account: adasMachine.Account, Service: adasMachine.Service}, false, "full"},
		{"no-entry-any-more", adasMachine, true, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := newBoxUnder(t, row.holder)
			broker := b.exchangeFixture
			if row.losesItsEntry {
				broker = b.restarted(t)
			}
			b.dispatch.hold(person)
			before := b.dispatch.standIn.Calls()
			form := b.boxTrade(t, signInMachine, b.session)
			form.Set(oauthwire.FormMember, "true")
			status, body := broker.exchange(t, form, b.key)
			broker.requireHeld(t, accessTokenOf(t, status, body), false)
			requireMember(t, body, row.member)
			b.requireHolder(t)
			if asked := b.dispatch.standIn.Calls() - before; asked != 0 {
				t.Errorf("the trade and its introspections asked Dispatch %d questions, want none", asked)
			}
		})
	}
}

func TestAPanesNameIsJudgedByThePersonOfItsRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		now  []google.GoogleEntry
	}{
		{"the-entry-names-another-person", []google.GoogleEntry{{Account: adasMachine.Account, Service: adasMachine.Service, Project: otherProject, Person: otherPerson}}},
		{"the-entry-names-nobody", []google.GoogleEntry{{Account: adasMachine.Account, Service: adasMachine.Service}}},
		{"the-entry-is-gone", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b, pane, machine := newBoxUnder(t, adasMachine), newKey(t), google.Principal(adasMachine.Account)
			b.registersPane(t, machine, b.session, pane, 1)
			b.paneTrades(t, "the machine's pane's trade", machine, b.session, pane)
			if got, want := b.paneBinding(t, b.session), machine+" pane=true"; got != want {
				t.Fatalf("the binding of %s reads %s, want %s", b.session, got, want)
			}
			broker := b.restarted(t, row.now...)

			b.dispatch.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
			b.dispatch.hold(otherPerson)
			form := b.boxTrade(t, signInMachine, b.session)
			form.Set(oauthwire.FormMember, "true")
			status, body := broker.exchange(t, form, b.key)
			token := accessTokenOf(t, status, body)
			b.requireHolder(t)
			broker.requireHeld(t, token, false)
			requireMember(t, body, "limited")

			b.dispatch.hold(person)
			broker.requireHeld(t, token, true)
			status, body = broker.exchange(t, b.boxTrade(t, signInMachine, b.session), b.key)
			refusedTheName(t, status, body, b.session)
		})
	}
}

func TestALapsedNameOfAPersonsMachineIsJudgedByThatPerson(t *testing.T) {
	t.Parallel()
	b := newBoxUnder(t, adasMachine)
	b.lapses(t, b.session)
	token := b.exchanged(t, b.boxTrade(t, signInMachine, b.session), b.key)
	b.requireHolder(t)
	b.requireHeld(t, token, false)
	b.dispatch.hold(person)
	b.requireHeld(t, token, true)
}
