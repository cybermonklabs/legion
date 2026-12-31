package oauth_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

const (
	secondMachine = "example-second@example-project.iam.gserviceaccount.com"
	secondFleet   = "example-second"
)

func newTwoMachineFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(*oauth.Config) {}, listing(nil, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet},
		google.GoogleEntry{Account: secondMachine, Service: secondFleet}))
}

func machineTrade(t *testing.T, f *signInFixture, account, session string) (int, map[string]any) {
	t.Helper()
	form := exchangeForm(f.machineToken(t, account, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	return f.exchange(t, form, newKey(t))
}

func personTrade(t *testing.T, f *signInFixture, login, machine, session string) (int, map[string]any) {
	t.Helper()
	form := signInForm(f.personToken(t, login, deviceAudience, true, signInDomain), f.machineToken(t, machine, machineAudience, true), session)
	return f.exchange(t, form, newKey(t))
}

func refusedSayingAll(t *testing.T, status int, body map[string]any, session string, says ...string) {
	t.Helper()
	refusedTheName(t, status, body, session)
	hint, _ := body["error_description"].(string)
	for _, said := range says {
		if !strings.Contains(hint, said) {
			t.Errorf("the refusal reads %q, which does not say %q", hint, said)
		}
	}
}

func sayingNone(t *testing.T, body map[string]any, private ...string) {
	t.Helper()
	hint, _ := body["error_description"].(string)
	for _, said := range private {
		if strings.Contains(fold.ASCII(hint), fold.ASCII(said)) {
			t.Errorf("the refusal reads %q, which names %q", hint, said)
		}
	}
}

func holderOf(t *testing.T, f *signInFixture, session string) string {
	t.Helper()
	var holder string
	if err := f.pool.QueryRow(context.Background(), `select principal from oauth_session_bindings where session = $1`, session).Scan(&holder); err != nil {
		t.Fatalf("read the holder of %s: %v", session, err)
	}
	return holder
}

func TestASessionThatTradedAsItsMachineKeepsItsNameOnceItsPersonSignsIn(t *testing.T) {
	t.Parallel()
	f := newTwoMachineFixture(t)
	const session = "resumed-session"
	status, body := machineTrade(t, f, signInMachine, session)
	accessTokenOf(t, status, body)

	status, body = personTrade(t, f, person, signInMachine, session)
	token := accessTokenOf(t, status, body)
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil {
		t.Fatalf("IntrospectAs: %v", err)
	}
	if !answer.Active || answer.Session != session || answer.Person != person || answer.Machine != signInMachine {
		t.Fatalf("the person's token introspects as active=%t session=%q person=%q machine=%q, want a live token of %s for %s on %s",
			answer.Active, answer.Session, answer.Person, answer.Machine, person, session, signInMachine)
	}
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Fatalf("after the person's trade %s is held by %q, want the machine still, %q", session, holder, google.Principal(signInMachine))
	}

	for _, trade := range []struct {
		name string
		run  func() (int, map[string]any)
	}{
		{"the machine's own trade", func() (int, map[string]any) { return machineTrade(t, f, signInMachine, session) }},
		{"another person's on a machine of the same account", func() (int, map[string]any) { return personTrade(t, f, otherPerson, signInMachine, session) }},
		{"the first person's again", func() (int, map[string]any) { return personTrade(t, f, person, signInMachine, session) }},
	} {
		status, body := trade.run()
		if status != http.StatusOK {
			t.Errorf("%s under %s = %d %v, want 200: the machine still holds the name", trade.name, session, status, body)
		}
	}
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Errorf("after every trade %s is held by %q, want the machine still, %q", session, holder, google.Principal(signInMachine))
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault
func TestAPersonHandoverTakesTheNameFromTheMachineThePersonTradesThrough(t *testing.T) {
	f := newTwoMachineFixture(t)
	const session = "handed-over-session"
	status, body := machineTrade(t, f, signInMachine, session)
	accessTokenOf(t, status, body)
	machine, to := google.Principal(signInMachine), exchange.PersonPrincipal(person)
	f.store.SetSessionHandovers([]oauthstore.SessionHandover{{Session: session, From: machine, To: to}})
	logged := capturedLog(t)

	status, body = personTrade(t, f, person, signInMachine, session)
	accessTokenOf(t, status, body)
	if holder := holderOf(t, f, session); holder != to {
		t.Fatalf("after the person's trade through %s, %s is held by %q, want the person the entry hands it to, %q", signInMachine, session, holder, to)
	}
	lines := logged.lines(`"msg":"broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares"`,
		`"session":"`+session+`"`, `"from":"`+machine+`"`, `"to":"`+to+`"`)
	if len(lines) != 1 {
		t.Fatalf("%d lines name the declared handover of %s from %s to %s; want 1", len(lines), session, machine, to)
	}
}

func TestAPersonIsRefusedANameTheyAreNotAdmittedUnder(t *testing.T) {
	t.Parallel()
	f := newTwoMachineFixture(t)
	status, body := machineTrade(t, f, signInMachine, "first-machine-session")
	accessTokenOf(t, status, body)
	status, body = personTrade(t, f, person, secondMachine, "first-machine-session")
	refusedSayingAll(t, status, body, "first-machine-session",
		"a machine's own Google identity", "Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`")
	if holder := holderOf(t, f, "first-machine-session"); holder != google.Principal(signInMachine) {
		t.Errorf("after the refusal first-machine-session is held by %q, want the machine still", holder)
	}

	status, body = personTrade(t, f, person, signInMachine, "persons-own-session")
	accessTokenOf(t, status, body)
	for _, refused := range []func() (int, map[string]any){
		func() (int, map[string]any) {
			return personTrade(t, f, otherPerson, signInMachine, "persons-own-session")
		},
		func() (int, map[string]any) { return machineTrade(t, f, signInMachine, "persons-own-session") },
	} {
		status, body := refused()
		refusedSayingAll(t, status, body, "persons-own-session", "belongs to another identity: another person, who holds it until", "Ask under a name of your own.")
		sayingNone(t, body, person)
	}
}

func TestAPersonOnAMachineIsRefusedANameItsEntryFixes(t *testing.T) {
	t.Parallel()
	const fixedName = "example-box-fixed"
	f := newSignInFixtureWith(t, func(*oauth.Config) {}, listing(nil, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Session: fixedName}))
	status, body := machineTrade(t, f, signInMachine, fixedName)
	accessTokenOf(t, status, body)
	status, body = personTrade(t, f, person, signInMachine, fixedName)
	refusedSayingAll(t, status, body, fixedName, "belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own.")
	if hint, _ := body["error_description"].(string); strings.Contains(hint, signInMachine) {
		t.Errorf("the refusal reads %q, which names the machine's account", hint)
	}
}

func TestAPersonIsNotAdmittedWhereTheirMachineCouldNotTradeItself(t *testing.T) {
	t.Parallel()
	const fixedName, earlierName = "example-box-fixed", "example-box-earlier"
	f := newSignInFixtureWith(t, func(*oauth.Config) {}, listing(nil, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Session: fixedName}))
	if _, err := f.store.BindSession(context.Background(), earlierName, google.Principal(signInMachine), false, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("the machine's claim of %s under its earlier entry: %v", earlierName, err)
	}
	if status, body := machineTrade(t, f, signInMachine, earlierName); status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("the machine's own trade under %s = %d %v, want 400 invalid_request: its entry fixes %s now", earlierName, status, body, fixedName)
	}
	status, body := personTrade(t, f, person, signInMachine, earlierName)
	refusedOfferingOnlyAnotherName(t, status, body, earlierName)
	if holder := holderOf(t, f, earlierName); holder != google.Principal(signInMachine) {
		t.Errorf("%s is held by %q, want the machine still, %q", earlierName, holder, google.Principal(signInMachine))
	}
}

func refusedOfferingOnlyAnotherName(t *testing.T, status int, body map[string]any, session string) {
	t.Helper()
	refusedSayingAll(t, status, body, session, "a machine's own Google identity, which holds it until 90 days after the last token minted under it expires and may not trade under it now. Ask under a name of your own.")
	sayingNone(t, body, "Trade under it as that machine", "signed in on that machine", signInMachine)
}

func TestAPersonIsAdmittedOnlyWhileTheirMachinesOwnTradeWouldBeGranted(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Listed: []string{otherPerson}}}, person, otherPerson)
	f := newSignInFixtureWith(t, d.configure, listing(nil, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet, Person: otherPerson, Project: project}))
	status, body := machineTrade(t, f, signInMachine, session)
	accessTokenOf(t, status, body)
	status, body = personTrade(t, f, person, signInMachine, session)
	expectTrade(t, "the person's trade while the machine's own would be granted", status, body, http.StatusOK, "", "")

	d.hold(otherPerson)
	status, body = machineTrade(t, f, signInMachine, session)
	expectTrade(t, "the machine's own trade while Dispatch holds its entry's person", status, body, http.StatusBadRequest, oauthwire.MembershipHeld, heldWords(otherPerson))
	status, body = personTrade(t, f, person, signInMachine, session)
	refusedOfferingOnlyAnotherName(t, status, body, session)

	d.standIn.SetHeld(otherPerson, false)
	d.standIn.SetRow(project, projectaccesstest.Row{Visibility: "private"})
	d.pastCache()
	status, body = machineTrade(t, f, signInMachine, session)
	expectTrade(t, "the machine's own trade once its entry's person no longer sees the project", status, body, http.StatusBadRequest, "invalid_request", "cannot see")
	status, body = personTrade(t, f, person, signInMachine, session)
	refusedOfferingOnlyAnotherName(t, status, body, session)
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Errorf("%s is held by %q, want the machine still, %q", session, holder, google.Principal(signInMachine))
	}
}

func newEntryPersonMachine(t *testing.T, session string, adjust func(*oauth.Config)) (*signInFixture, *holdDispatch) {
	t.Helper()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Listed: []string{otherPerson}}}, person, otherPerson)
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		adjust(c)
	}, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet, Person: otherPerson, Project: project}))
	status, body := machineTrade(t, f, signInMachine, session)
	accessTokenOf(t, status, body)
	return f, d
}

func expiresWithin(t *testing.T, f *signInFixture, what, token string, bound time.Duration) {
	t.Helper()
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil || !answer.Active {
		t.Fatalf("%s introspects %+v, %v, want a live token", what, answer, err)
	}
	if left := time.Until(time.Unix(answer.ExpiresAt, 0)); left > bound+time.Second {
		t.Errorf("%s expires in %s, want within %s: the machine's authorization is read again at the next trade", what, left, bound)
	}
}

func TestAnAdmittedTokenLivesNoLongerThanItsMachinesAuthorizationIsRead(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	f, d := newEntryPersonMachine(t, session, func(*oauth.Config) {})
	status, body := personTrade(t, f, person, signInMachine, session)
	expiresWithin(t, f, "the admitted token", accessTokenOf(t, status, body), 5*time.Minute)

	status, body = personTrade(t, f, person, signInMachine, "persons-own-session")
	own, err := f.provider.IntrospectAs(context.Background(), accessTokenOf(t, status, body), testReader)
	if err != nil || time.Until(time.Unix(own.ExpiresAt, 0)) <= 5*time.Minute {
		t.Errorf("the person's token under a name of their own introspects %+v, %v, want the ordinary lifetime, past five minutes", own, err)
	}

	d.standIn.SetNotHeldUntil(otherPerson, time.Now().Add(2*time.Minute))
	d.pastCache()
	status, body = personTrade(t, f, person, signInMachine, session)
	expiresWithin(t, f, "the token admitted while Dispatch serves the entry's person for two minutes", accessTokenOf(t, status, body), 2*time.Minute)

	d.hold(otherPerson)
	status, body = personTrade(t, f, person, signInMachine, session)
	refusedOfferingOnlyAnotherName(t, status, body, session)
}

func TestAnAdmittedTokensDeadlineIsFixedAtTheGateAndNotCountedAgain(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	var armed atomic.Bool
	var reads atomic.Int64
	moving := clocktest.WithNow(clocktest.Held(), func() time.Time {
		if armed.Load() && reads.Add(1) > 1 {
			return time.Now().Add(3 * time.Minute)
		}
		return time.Now()
	})
	f, d := newEntryPersonMachine(t, session, func(c *oauth.Config) { c.Exchange.Clock = moving })
	served := time.Now().Add(2 * time.Minute)
	d.standIn.SetNotHeldUntil(otherPerson, served)
	d.pastCache()
	armed.Store(true)
	status, body := personTrade(t, f, person, signInMachine, session)
	answer, err := f.provider.IntrospectAs(context.Background(), accessTokenOf(t, status, body), testReader)
	if err != nil || !answer.Active || answer.ExpiresAt > served.Unix() {
		t.Errorf("the admitted token introspects %+v, %v, want live and expiring by %s, the deadline its machine's person is served until", answer, err, served.UTC())
	}
}

func TestASelectedAccessClockKeepsTheMachinesAdmissionDeadline(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Listed: []string{otherPerson}},
	}, person, otherPerson)
	d.gate = hold.New(hold.Config{Access: d.access, Now: selected.Now})
	until := selected.Now().Add(120 * time.Second)
	d.standIn.SetNotHeldUntil(otherPerson, until)
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		d.configure(c)
		c.AccessLifetime = time.Hour
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
		c.Exchange.Clock = clocktest.WithNow(clock.Real(), selected.Now)
	}, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet, Person: otherPerson, Project: project}))
	status, body := machineTrade(t, f, signInMachine, "selected-admission")
	accessTokenOf(t, status, body)
	status, body = personTrade(t, f, person, signInMachine, "selected-admission")
	token := accessTokenOf(t, status, body)
	f.requireAccessExpiry(t, token, body, until, 120)
}

func TestAnAdmittedApproveGrantEndsByItsMachinesDeadline(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	f, d := newEntryPersonMachine(t, session, func(c *oauth.Config) { c.Approve = approveSettings() })
	grants := oauthstore.ApproveGrants{Store: oauthstore.New(f.pool)}
	for _, c := range []struct {
		name  string
		until time.Time
		bound time.Duration
	}{
		{"an admission five minutes long", time.Time{}, 5 * time.Minute},
		{"Dispatch serving the entry's person two minutes more", time.Now().Add(2 * time.Minute), 2 * time.Minute},
	} {
		d.standIn.SetNotHeldUntil(otherPerson, c.until)
		d.pastCache()
		latest := time.Now().Add(c.bound + time.Second)
		status, body := f.exchange(t, f.placeholderForm(t, session), newKey(t))
		if status != http.StatusOK {
			t.Fatalf("%s: the placeholder trade = %d %v, want 200", c.name, status, body)
		}
		if seconds, _ := body["expires_in"].(float64); seconds <= 0 || seconds > c.bound.Seconds() {
			t.Errorf("%s: expires_in = %v, want at most %v seconds", c.name, body["expires_in"], c.bound.Seconds())
		}
		id, _ := body[oauthwire.ExtraGrantID].(string)
		grant, err := grants.MintedByID(context.Background(), strings.TrimPrefix(id, "approve:"))
		if err != nil {
			t.Fatalf("%s: the grant %s: %v", c.name, id, err)
		}
		if grant.ExpiresAt.After(latest) {
			t.Errorf("%s: the grant ends at %s, want by %s", c.name, grant.ExpiresAt.UTC(), latest.UTC())
		}
		minted, err := f.provider.MintGrantToken(context.Background(), grant, thumbprint(t, newKey(t)))
		if err != nil {
			t.Fatal(err)
		}
		expiresWithin(t, f, c.name+": the grant's token", minted, c.bound)
	}
}

func TestAnUndecidedMachineIsTemporarilyUnavailable(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	f, d := newEntryPersonMachine(t, session, func(*oauth.Config) {})
	d.standIn.SetProjectsDown(true)
	d.pastCache()
	status, body := machineTrade(t, f, signInMachine, session)
	expectTrade(t, "the machine's own trade while Dispatch cannot be asked about its project", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "try again")
	status, body = personTrade(t, f, person, signInMachine, session)
	expectTrade(t, "the person's trade through it", status, body, http.StatusServiceUnavailable, "temporarily_unavailable",
		"Whether the machine this sign-in acts through may write under the session name could not be decided; try again.")
	sayingNone(t, body, otherPerson, signInMachine)
}

func TestARefusalNamesAPodsAccountByItsKindAlone(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	f.registers(t, otherAccount, "pod-uid-2", "implementer-g1")
	f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	status, body := f.exchange(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-2"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	refusedSayingAll(t, status, body, "implementer-g1", "a Kubernetes service account's pods", "Ask under a name of your own.")
	if hint, _ := body["error_description"].(string); strings.Contains(hint, account) || strings.Contains(hint, otherAccount) || status != http.StatusBadRequest {
		t.Errorf("the refusal reads %d %q, which names an account", status, hint)
	}
}
