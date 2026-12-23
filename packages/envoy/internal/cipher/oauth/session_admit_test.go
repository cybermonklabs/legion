package oauth_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fold"
)

// The second machine these tests list beside signInMachine, an account of a fleet of its own.
const (
	secondMachine = "example-second@example-project.iam.gserviceaccount.com"
	secondFleet   = "example-second"
)

// newTwoMachineFixture is a sign-in fixture that lists signInMachine and secondMachine.
func newTwoMachineFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(*oauth.Config) {}, listing(nil, nil,
		google.GoogleEntry{Account: signInMachine, Service: signInFleet},
		google.GoogleEntry{Account: secondMachine, Service: secondFleet}))
}

// machineTrade is account's own trade under session as a TypeScript client on that machine makes
// it while nobody is signed in there: the machine's Google identity token, declining the launcher
// credential.
func machineTrade(t *testing.T, f *signInFixture, account, session string) (int, map[string]any) {
	t.Helper()
	form := exchangeForm(f.machineToken(t, account, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	return f.exchange(t, form, newKey(t))
}

// personTrade is login's trade of their sign-in on machine under session.
func personTrade(t *testing.T, f *signInFixture, login, machine, session string) (int, map[string]any) {
	t.Helper()
	form := signInForm(f.personToken(t, login, deviceAudience, true, signInDomain), f.machineToken(t, machine, machineAudience, true), session)
	return f.exchange(t, form, newKey(t))
}

// refusedSayingAll fails t unless the trade was refused the held name session, with a hint that
// says each of says.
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

// sayingNone fails t unless the refusal in body says none of private: who else holds a name is
// not a stranger's to learn.
func sayingNone(t *testing.T, body map[string]any, private ...string) {
	t.Helper()
	hint, _ := body["error_description"].(string)
	for _, said := range private {
		if strings.Contains(fold.ASCII(hint), fold.ASCII(said)) {
			t.Errorf("the refusal reads %q, which names %q", hint, said)
		}
	}
}

// holderOf is the principal that holds session.
func holderOf(t *testing.T, f *signInFixture, session string) string {
	t.Helper()
	var holder string
	if err := f.pool.QueryRow(context.Background(), `select principal from oauth_session_bindings where session = $1`, session).Scan(&holder); err != nil {
		t.Fatalf("read the holder of %s: %v", session, err)
	}
	return holder
}

// TestASessionThatTradedAsItsMachineKeepsItsNameOnceItsPersonSignsIn: a session's client trades
// its machine's own identity while nobody is signed in on the machine. Once its person signs in
// there, the session, started again under its own id, trades as the person with that machine as
// the actor, and is answered a token of the person under the same name: the machine's token proves
// what the machine's own trade proves, so the person is admitted under the name the machine
// holds. The machine keeps holding it, so its own trade under the name goes on passing, and
// another person signed in on a machine of the same account is admitted the same way: none of
// them can exclude the others.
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
	if answer.SessionBoundAt != nil {
		t.Errorf("the person's token introspects with binding start %v, want none: the machine holds %s", answer.SessionBoundAt, session)
	}
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Fatalf("after the person's trade %s is held by %q, want the machine still, %q", session, holder, google.Principal(signInMachine))
	}

	for _, trade := range []struct {
		name   string
		person string
		run    func() (int, map[string]any)
	}{
		{"the machine's own trade", "", func() (int, map[string]any) { return machineTrade(t, f, signInMachine, session) }},
		{"another person's on a machine of the same account", otherPerson, func() (int, map[string]any) { return personTrade(t, f, otherPerson, signInMachine, session) }},
		{"the first person's again", person, func() (int, map[string]any) { return personTrade(t, f, person, signInMachine, session) }},
	} {
		status, body := trade.run()
		if status != http.StatusOK {
			t.Errorf("%s under %s = %d %v, want 200: the machine still holds the name", trade.name, session, status, body)
			continue
		}
		if trade.person == "" {
			continue
		}
		answer, err := f.provider.IntrospectAs(context.Background(), accessTokenOf(t, status, body), testReader)
		if err != nil {
			t.Fatalf("%s: IntrospectAs: %v", trade.name, err)
		}
		if !answer.Active || answer.Session != session || answer.Person != trade.person || answer.Machine != signInMachine {
			t.Errorf("%s: token introspects as active=%t session=%q person=%q machine=%q, want a live token of %s for %s on %s",
				trade.name, answer.Active, answer.Session, answer.Person, answer.Machine, trade.person, session, signInMachine)
		}
		if answer.SessionBoundAt != nil {
			t.Errorf("%s: token introspects with binding start %v, want none: the machine holds %s", trade.name, answer.SessionBoundAt, session)
		}
	}
	if holder := holderOf(t, f, session); holder != google.Principal(signInMachine) {
		t.Errorf("after every trade %s is held by %q, want the machine still, %q", session, holder, google.Principal(signInMachine))
	}
}

// TestAPersonIsRefusedANameTheyAreNotAdmittedUnder: a person is admitted under a name of the
// machine it signed in on alone. Signed in on a machine of another account, the person is refused
// the name the first machine holds, and told to trade as that machine or as a person signed in on
// it. A name a person holds as their own is refused to another person signed in on the same
// machine, and to the machine, each told only that another person holds it, and never who.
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

// TestAPersonOnAMachineIsRefusedANameItsEntryFixes: a name the configuration fixes for a machine's
// entry is that entry's alone, so the person signed in on the machine is refused it, though the
// machine acts for them, and the refusal says the configuration holds it and names no holder.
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

// TestAPersonIsNotAdmittedWhereTheirMachineCouldNotTradeItself: a person is admitted under a name
// of the machine they signed in on only where that machine's own trade under the name would be
// granted now. A machine whose entry now fixes another session still holds a name it wrote under
// before, for the retention, and its own trade under that name is refused, so the person signed in
// on it is refused the name too, and the name stays the machine's.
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

// refusedOfferingOnlyAnotherName fails t unless the trade was refused session, held by its own
// machine, whose own trade under it would be refused now, with a hint offering only another name:
// neither that machine nor a person on it may trade under the name.
func refusedOfferingOnlyAnotherName(t *testing.T, status int, body map[string]any, session string) {
	t.Helper()
	refusedSayingAll(t, status, body, session, "a machine's own Google identity, which holds it until 90 days after the last token minted under it expires and may not trade under it now. Ask under a name of your own.")
	sayingNone(t, body, "Trade under it as that machine", "signed in on that machine", signInMachine)
}

// TestAPersonIsAdmittedOnlyWhileTheirMachinesOwnTradeWouldBeGranted: a machine whose entry names
// a person and a project trades as that person, so its own trade is granted only while Dispatch
// serves that person and the person sees the project. Another person signed in on a machine of the
// account is admitted under the machine's name while the machine's own trade would be granted, and
// refused it once Dispatch holds the entry's person, and again once that person no longer sees the
// project, though the signed-in person's own trade passes every other check.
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

// newEntryPersonMachine is a sign-in fixture whose one machine's entry names otherPerson and the
// project, which Dispatch lists otherPerson on, and the machine's own trade under session, which
// holds that name for the machine. adjust changes the broker's configuration further.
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

// expiresWithin fails t unless token introspects live and expires no later than bound from now.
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

// TestAnAdmittedTokenLivesNoLongerThanItsMachinesAuthorizationIsRead: the machine's authorization
// is read at the trade alone, so a token admitted under the machine's name lives at most five
// minutes, and no later than the deadline Dispatch serves the machine's entry person until. A hold
// of that person after the admission so reaches the session at its next trade, which is refused.
// A token the same person trades through the same machine under a name of their own is not
// admitted, and lives the broker's ordinary lifetime.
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

// TestAnAdmittedTokensDeadlineIsFixedAtTheGateAndNotCountedAgain: the deadline an admission holds
// its token to is fixed as a moment when the gate answers, and the exchange's later reads of its
// clock do not count it again: here every read after actingMachine's, StartAccessLifetime's
// included, is three minutes later, and the token still expires by the moment Dispatch serves the
// machine's entry person until. The library mints with the wall clock, which no test moves, so the
// mint's own hold to that moment is oauthstore's TestAnAdmittedSessionsTokenEndsByItsDeadline.
func TestAnAdmittedTokensDeadlineIsFixedAtTheGateAndNotCountedAgain(t *testing.T) {
	t.Parallel()
	const session = "entry-person-session"
	// reads counts the exchange clock's reads once armed: the first, actingMachine's after the
	// gate's answer, is the wall clock, and every later one three minutes past it.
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

// TestAnAdmittedApproveGrantEndsByItsMachinesDeadline: a person admitted under their machine's
// name who trades for the approve placeholder gets a grant held to the same deadline as an
// admitted token: its stored end, the seconds its answer names and the token the broker mints for
// it all end within five minutes, and by the deadline Dispatch serves the machine's entry person
// until.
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

// TestAnUndecidedMachineIsTemporarilyUnavailable: where the machine holds the name and Dispatch
// cannot be asked whether its entry's person sees the project, the machine's own trade is refused
// temporarily_unavailable, and so is the person's trade through it, which a client trades again
// on, never the final held-name refusal, and naming neither the entry's person nor the machine.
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

// TestARefusalNamesAPodsAccountByItsKindAlone: a name a pod's account holds is refused to a pod
// of another account, naming the holder as a Kubernetes service account's pods and neither
// account.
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
