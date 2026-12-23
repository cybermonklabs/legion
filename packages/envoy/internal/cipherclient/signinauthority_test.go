// packages/envoy/internal/cipherclient/signinauthority_test.go
//
// Which launcher credential a machine's sessions enrol under, and when the answer changes.
//
// These lock `agent-secrets-helper`'s rule — a session enrols under the person signed in on the
// box as the helper's own user, and under the machine otherwise — in the package whose tests
// run anywhere, because the helper's own suite needs a unix socket whose peer the kernel can
// pin (SO_PEERPIDFD, Linux 6.5), which a pod under gVisor has not got. The helper's side of it
// (the enrolment body, and the retry when the broker refuses a person's credential) is locked
// in internal/cipher/helper, for CI to run at the head.

package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// signInRig is a box: an issuer a person signs in at, a broker that mints their launcher
// credential, and the store this machine keeps the sign-in in.
type signInRig struct {
	issuer    *oidctest.Issuer
	flow      *DeviceFlow
	broker    *stubBroker
	store     SignInStore
	authority *SignInAuthority
	signIns   int
}

// newSignInRig is that box, with the broker answering credential ids in turn
// (credential-1, credential-2, …) unless answer says otherwise. Its device flow and its authority
// hold one client of the test's own transport (ownTransport) from before their first call, so every
// request of the rig goes on it: the flow's to the issuer, and the broker trades of each client
// Current builds, which takes the authority's HTTP.
func newSignInRig(t *testing.T, answer func(n int, form url.Values) (int, map[string]any)) *signInRig {
	t.Helper()
	const clientID, clientSecret = "ex" + "ample-device-client", "example-device-secret"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	issuer.EnableDeviceFlow(key, clientID, clientSecret)
	client := &http.Client{Transport: ownTransport(t)}
	flow := &DeviceFlow{Issuer: issuer.URL(), ClientID: clientID, ClientSecret: clientSecret, HTTP: client}
	if answer == nil {
		answer = func(n int, _ url.Values) (int, map[string]any) { return 200, mintedToken(n + 1) }
	}
	broker := newStubBroker(t, answer)
	store := storeFor(t)
	return &signInRig{
		issuer: issuer, flow: flow, broker: broker, store: store,
		authority: &SignInAuthority{
			Store:     store,
			Machine:   &scriptedSource{token: "this-machine's-identity-token", tokenType: oauthwire.SubjectTokenTypeGoogle, describe: "this machine"},
			Flow:      flow,
			BrokerURL: broker.Address(),
			HTTP:      client,
		},
	}
}

// mintedToken is the broker's answer to a trade: an access token bound to the caller's key and
// the launcher credential that trade minted.
func mintedToken(n int) map[string]any {
	return map[string]any{
		"access_token": fmt.Sprintf("access-token-%d", n), "token_type": "DPoP", "expires_in": 3600,
		"credential_id": fmt.Sprintf("credential-%d", n), "credential_expires_at": "2099-01-01T00:00:00Z",
	}
}

// signIn is a person signing in on this box as `agent-secrets login` does: the device grant at
// the rig's issuer, and the record it leaves, with a box key and a thumbprint of its own —
// signing in again makes a key of its own, which is what makes it another sign-in. The person
// approves the code before the rig asks for the token, so the rig redeems the approved code with
// one token request, the device-code grant DeviceFlow.Wait's poll sends, and reads the answer as
// Wait does (DeviceFlow.signIn). Wait sends its first poll only once the issuer's interval has
// passed, LeastDeviceInterval at least, which here would only wait on a code already approved. A
// test whose subject is DeviceFlow.Wait calls Wait itself.
func (r *signInRig) signIn(t *testing.T, person string) SignInRecord {
	t.Helper()
	ctx := context.Background()
	r.issuer.SignInByDefault(map[string]any{"sub": person, "email": person, "email_verified": true})
	authorization, err := r.flow.Start(ctx)
	if err != nil {
		t.Fatalf("start %s's sign-in: %v", person, err)
	}
	if err := r.issuer.ApproveDeviceCode(authorization.UserCode); err != nil {
		t.Fatalf("%s types the code in: %v", person, err)
	}
	config, err := r.flow.discover(ctx)
	if err != nil {
		t.Fatalf("read the issuer of %s's sign-in: %v", person, err)
	}
	token, err := config.Exchange(r.flow.context(ctx), "",
		oauth2.SetAuthURLParam("grant_type", deviceCodeGrantType),
		oauth2.SetAuthURLParam("device_code", authorization.DeviceCode))
	if err != nil {
		t.Fatalf("redeem %s's approved code: %v", person, err)
	}
	granted, err := r.flow.signIn(token, true)
	if err != nil {
		t.Fatalf("%s's sign-in: %v", person, err)
	}
	r.signIns++
	record := signedIn(t, person)
	record.Issuer, record.ClientID = r.flow.Issuer, r.flow.ClientID
	record.RefreshToken = granted.RefreshToken
	record.Thumbprint = fmt.Sprintf("thumbprint-%d-of-%s", r.signIns, person)
	if err := r.store.Write(record); err != nil {
		t.Fatalf("keep %s's sign-in: %v", person, err)
	}
	return record
}

// TestNobodySignedInLeavesTheMachinesOwnAuthority: with no sign-in on the box, the authority
// answers nothing at all — no error and no trade — and the caller enrols under its own machine
// credential.
func TestNobodySignedInLeavesTheMachinesOwnAuthority(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	authority, err := rig.authority.Current(context.Background())
	if authority != nil || err != nil {
		t.Fatalf("with nobody signed in the authority answered %+v, %v; want nil and no error", authority, err)
	}
	if n := len(rig.broker.Requests()); n != 0 {
		t.Fatalf("with nobody signed in the authority made %d trades; want none", n)
	}
}

// TestSignedInNamesTheSignInCurrentWouldActUnderWithNoTrade: SignedIn reads the store alone. It
// names nobody on a box with no sign-in; the person and the thumbprint of the one sign-in; another
// thumbprint once the person signs in again, which makes a key of its own; the refusal Current
// gives for two people with nothing naming which; and the one PersonVar names. None of it trades.
func TestSignedInNamesTheSignInCurrentWouldActUnderWithNoTrade(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	if person, thumbprint, err := rig.authority.SignedIn(); person != "" || thumbprint != "" || err != nil {
		t.Fatalf("with nobody signed in SignedIn = %q, %q, %v; want nobody and no error", person, thumbprint, err)
	}
	first := rig.signIn(t, "ada@example.com")
	if person, thumbprint, err := rig.authority.SignedIn(); person != first.Person || thumbprint != first.Thumbprint || err != nil {
		t.Fatalf("SignedIn = %q, %q, %v; want %q, %q", person, thumbprint, err, first.Person, first.Thumbprint)
	}
	again := rig.signIn(t, "ada@example.com")
	if _, thumbprint, err := rig.authority.SignedIn(); thumbprint != again.Thumbprint || thumbprint == first.Thumbprint || err != nil {
		t.Fatalf("after a second sign-in SignedIn names %q, %v; want the new key's %q", thumbprint, err, again.Thumbprint)
	}
	grace := rig.signIn(t, "grace@example.com")
	if _, _, err := rig.authority.SignedIn(); err == nil || !strings.Contains(err.Error(), "2 people are signed in") {
		t.Fatalf("with two people signed in and none named SignedIn answered %v; want Current's refusal", err)
	}
	rig.authority.Person = grace.Person
	if person, thumbprint, err := rig.authority.SignedIn(); person != grace.Person || thumbprint != grace.Thumbprint || err != nil {
		t.Fatalf("with %s named SignedIn = %q, %q, %v; want %q, %q", PersonVar, person, thumbprint, err, grace.Person, grace.Thumbprint)
	}
	if n := len(rig.broker.Requests()); n != 0 {
		t.Fatalf("SignedIn made %d trades; want none", n)
	}
}

// TestASignInMadeWhileTheProcessRunsIsTakenAtTheNextEnrolment: the box's state decides, not the
// moment the process started, so the helper needs no restart after `agent-secrets login`. The
// credential is the person's, and the trade carried their identity token with this machine's as
// the actor.
func TestASignInMadeWhileTheProcessRunsIsTakenAtTheNextEnrolment(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	rig := newSignInRig(t, nil)
	if authority, err := rig.authority.Current(context.Background()); authority != nil || err != nil {
		t.Fatalf("before the sign-in: %+v, %v; want nil and no error", authority, err)
	}
	record := rig.signIn(t, person)

	authority, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatalf("after the sign-in: %v", err)
	}
	if authority == nil {
		t.Fatal("a sign-in made while the process runs was not taken: the authority still answers nothing")
	}
	if authority.Operator != person {
		t.Errorf("the authority acts for %q, want %q", authority.Operator, person)
	}
	if authority.CredentialID != "credential-1" {
		t.Errorf("the authority names credential %q, want the one the trade minted", authority.CredentialID)
	}
	boxKey, err := record.Key()
	if err != nil {
		t.Fatal(err)
	}
	if !authority.Key.Equal(boxKey) {
		t.Error("the authority signs with a key that is not the sign-in's box key, which is the key the broker bound the credential to")
	}
	trades := rig.broker.Requests()
	if len(trades) != 1 {
		t.Fatalf("the authority made %d trades, want one", len(trades))
	}
	form := trades[0].Form
	if got := form.Get("subject_token_type"); got != oauthwire.SubjectTokenTypePerson {
		t.Errorf("the trade's subject is %q, want the person's own identity token", got)
	}
	if got := form.Get("actor_token_type"); got != oauthwire.ActorTokenTypeMachine {
		t.Errorf("the trade's actor is %q, want this machine's identity token", got)
	}
	// The exchange fixes no session for a sign-in and refuses a name belonging to another
	// identity, so a person's trade asks under a name of their own rather than the one this
	// machine trades its own identity under.
	session := form.Get("session")
	if !strings.Contains(session, person) || !strings.Contains(session, record.Thumbprint[:12]) {
		t.Errorf("the trade asked under the session %q, want one naming the person and their box key", session)
	}
}

// TestTheTokenInHandServesEveryEnrolmentUntilItLapses: asking at every enrolment costs a read of
// the store, never a trade of its own, so a box registering sessions all day signs one person in
// once.
func TestTheTokenInHandServesEveryEnrolmentUntilItLapses(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	rig.signIn(t, "ada@example.com")
	for i := range 3 {
		if _, err := rig.authority.Current(context.Background()); err != nil {
			t.Fatalf("enrolment %d: %v", i, err)
		}
	}
	if n := len(rig.broker.Requests()); n != 1 {
		t.Fatalf("three enrolments made %d trades; want one, the token in hand serving the rest", n)
	}
}

// TestARevokedSignInFallsBackToTheMachine: the broker refuses the trade once the person has
// revoked the sign-in, which is a definite answer — that sign-in is over — so the authority
// answers nothing, the caller enrols under the machine, and nothing asks again until somebody
// signs in afresh. It logs the refusal once, with the person and the code, and prints none of the
// broker's words, which the log redaction does not read: here they plant a credential in a URL. It
// adds no command of its own either: the broker's words say what ends a refusal where a login does.
func TestARevokedSignInFallsBackToTheMachine(t *testing.T) {
	t.Parallel()
	const refusal = "sign in again at https://not-a-secret-user:not-a-secret-password@issuer.example/?access_token=not-a-secret-token"
	rig := newSignInRig(t, func(int, url.Values) (int, map[string]any) {
		return 400, map[string]any{"error": "invalid_grant", "error_description": refusal}
	})
	logged := &logtest.Recorder{}
	rig.authority.Log = slog.New(logged)
	rig.signIn(t, "ada@example.com")
	for i := range 3 {
		authority, err := rig.authority.Current(context.Background())
		if authority != nil || err != nil {
			t.Fatalf("enrolment %d under a revoked sign-in answered %+v, %v; want nil and no error, so the session enrols under this machine", i, authority, err)
		}
	}
	if n := len(rig.broker.Requests()); n != 1 {
		t.Fatalf("a revoked sign-in was traded %d times; want once, the refusal remembered", n)
	}
	records := logged.Records()
	if len(records) != 1 || records[0].Level != slog.LevelWarn ||
		records[0].Message != "this machine's sign-in was refused; sessions enrol under this machine's own authority" {
		t.Fatalf("the authority logged %v; want one WARN that the sign-in was refused", messagesOf(records))
	}
	attrs := attrsOf(t, records[0])
	if attrs["person"] != "ada@example.com" || attrs["code"] != "invalid_grant" {
		t.Errorf("the refused sign-in's line carries %v; want ada@example.com and invalid_grant", attrs)
	}
	for key, value := range attrs {
		for _, secret := range []string{"not-a-secret-user", "not-a-secret-password", "not-a-secret-token"} {
			if strings.Contains(value, secret) {
				t.Errorf("the refused sign-in's line carries %s=%q: it prints %s from the broker's words", key, value, secret)
			}
		}
		if strings.Contains(value, SignInCommand) || key == "command" {
			t.Errorf("the refused sign-in's line carries %s=%q: it names a login the broker's words did not", key, value)
		}
	}
}

// TestSigningInAgainAfterARevokeIsANewSignIn: the refusal is remembered against the record it
// refused, and `agent-secrets login` writes a record with a box key of its own, so the box works
// again with no restart.
func TestSigningInAgainAfterARevokeIsANewSignIn(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	refuse := true
	rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if refuse {
			return 400, map[string]any{"error": "invalid_grant", "error_description": "this sign-in was revoked"}
		}
		return 200, mintedToken(n + 1)
	})
	rig.signIn(t, person)
	if authority, _ := rig.authority.Current(context.Background()); authority != nil {
		t.Fatalf("a revoked sign-in answered %+v; want nil", authority)
	}

	refuse = false
	rig.signIn(t, person)
	authority, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatalf("after signing in again: %v", err)
	}
	if authority == nil || authority.Operator != person {
		t.Fatalf("after signing in again the authority answered %+v; want %s's credential", authority, person)
	}
}

// TestARefusedCredentialIsTradedAgain: a launcher proof the broker rejects (the credential
// lapsed, or the sign-in was revoked with it) tells the authority, and the next call trades
// rather than presenting the same credential again — which is how one enrolment settles in one
// call instead of failing for the caller to retry.
func TestARefusedCredentialIsTradedAgain(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	rig.signIn(t, "ada@example.com")
	first, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.authority.Refused(context.Background(), first.CredentialID); err != nil {
		t.Fatal(err)
	}
	second, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second == nil || second.CredentialID == first.CredentialID {
		t.Fatalf("after the broker refused %s the authority answered %+v; want a credential a fresh trade minted", first.CredentialID, second)
	}
	if n := len(rig.broker.Requests()); n != 2 {
		t.Fatalf("%d trades; want two: the first and the one the refusal asked for", n)
	}

	// A credential the authority no longer holds says nothing: the trade above replaced it.
	if err := rig.authority.Refused(context.Background(), first.CredentialID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.authority.Current(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(rig.broker.Requests()); n != 2 {
		t.Fatalf("%d trades; want two: a stale credential id must throw nothing away", n)
	}
}

// TestAWaitBehindATradeEndsWithTheWaitersContext: a trade holds the authority from its read of
// the held token to the broker's answer, on whatever context its caller gave, and the helper's
// own enrolments give one with no deadline. A pass-through call that finds such a trade in
// progress must still answer inside its own bound (A10), so its wait for the authority ends
// when its own context does, answering that context's error, and the trade it stood behind goes
// on to its own answer. Refused, which an enrolment calls on the same context, waits the same
// way.
//
// The named revert: put a sync.Mutex back as mu, and each wait runs until the trade ends, which
// it does only once the row lets it go or at the product's tradeTimeout (30 s), so the wait
// returns with the trade already over: the row fails naming that.
func TestAWaitBehindATradeEndsWithTheWaitersContext(t *testing.T) {
	t.Parallel()
	trading, release := make(chan struct{}), make(chan struct{})
	rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if n == 0 {
			close(trading)
			<-release
		}
		return 200, mintedToken(n + 1)
	})
	rig.signIn(t, "ada@example.com")
	var letGo sync.Once
	// Registered after the rig's own cleanups, so it runs before the stub broker closes, which
	// waits for the trade it holds.
	t.Cleanup(func() { letGo.Do(func() { close(release) }) })

	traded := make(chan error, 1)
	go func() {
		_, err := rig.authority.Current(context.Background())
		traded <- err
	}()
	testwait.Receive(t, "the first call's trade to reach the broker", trading)

	const bound = 200 * time.Millisecond
	waiters := []struct {
		name string
		wait func(ctx context.Context) error
	}{
		{"Current", func(ctx context.Context) error {
			authority, err := rig.authority.Current(ctx)
			if authority != nil {
				return fmt.Errorf("answered %+v while the trade it waited behind had not", authority)
			}
			return err
		}},
		{"Refused", func(ctx context.Context) error { return rig.authority.Refused(ctx, "credential-1") }},
	}
	for _, waiter := range waiters {
		ctx, cancel := context.WithTimeout(context.Background(), bound)
		answered := make(chan error, 1)
		go func() { answered <- waiter.wait(ctx) }()
		// The trade the wait stands behind answers only once the row lets it go, or ends at the
		// product's own tradeTimeout (30 s): a wait that outlived its context returns only once the
		// trade has ended, so its answer comes with the trade already over, and the row names that
		// below and where it reads the trade's answer.
		if err := testwait.Receive(t, waiter.name+" behind a trade that has not answered to end with its "+bound.String()+" context", answered); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s behind a trade, its context ended: %v; want the context's own error", waiter.name, err)
		}
		select {
		case err := <-traded:
			t.Fatalf("%s answered only after the trade it stood behind had ended (%v), though the row had not let the trade go: the wait ran until the trade's end, not its own context's", waiter.name, err)
		default:
		}
		cancel()
	}

	letGo.Do(func() { close(release) })
	if err := testwait.Receive(t, "the trade the waits stood behind to answer once it was let go", traded); err != nil {
		t.Fatalf("the trade the waits stood behind: %v; a trade that ended before the row let it go ended at tradeTimeout, so a wait behind it ran until then, not until its own context ended", err)
	}
	if n := len(rig.broker.Requests()); n != 1 {
		t.Fatalf("%d trades; want the one the waits stood behind, and none of their own", n)
	}
}

// TestARefreshTokenTheIssuerNoLongerHonoursFallsBackToTheMachine: Google, not the broker, is
// what refuses when a person revokes the grant there or it expires, and that refusal is as
// final as a revoke the broker records. Without it every enrolment on the box would fail — and
// ask the issuer again each time — instead of falling back to this machine's own authority,
// which Current's own contract promises. It is remembered, which the issuer honouring the token
// again proves: the box does not ask it.
func TestARefreshTokenTheIssuerNoLongerHonoursFallsBackToTheMachine(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	rig.signIn(t, "ada@example.com")
	rig.issuer.FailToken(400, "invalid_grant")
	for i := range 2 {
		authority, err := rig.authority.Current(context.Background())
		if authority != nil || err != nil {
			t.Fatalf("enrolment %d under a sign-in the issuer has ended answered %+v, %v; want nil and no error, so the session enrols under this machine", i, authority, err)
		}
	}
	rig.issuer.FailToken(0, "")
	authority, err := rig.authority.Current(context.Background())
	if authority != nil || err != nil {
		t.Fatalf("the issuer honouring the token again answered %+v, %v; want the refusal remembered until somebody signs in afresh", authority, err)
	}
	if n := len(rig.broker.Requests()); n != 0 {
		t.Fatalf("the broker was asked %d times to trade a sign-in the issuer had ended; want none", n)
	}
}

// TestARefusalARetryCanCureIsNotTheSignInEnding: the broker's 429 is a bucket that refills, not
// a person's revoke. Remembering one would enrol every later session on the box under this
// machine for the life of the process, silently giving each one less authority than its person
// has; so it is an error the caller sees, and the next enrolment trades again.
func TestARefusalARetryCanCureIsNotTheSignInEnding(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if n == 0 {
			return 429, map[string]any{"error": "slow_down", "error_description": "too many trades from this address"}
		}
		return 200, mintedToken(n)
	})
	rig.signIn(t, person)
	if authority, err := rig.authority.Current(context.Background()); authority != nil || err == nil {
		t.Fatalf("a 429 answered %+v, %v; want no authority and an error: nothing about this sign-in is settled", authority, err)
	}
	authority, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatalf("the enrolment after the 429: %v", err)
	}
	if authority == nil || authority.Operator != person {
		t.Fatalf("the enrolment after the 429 answered %+v; want %s's credential, the bucket having refilled", authority, person)
	}
}

// TestABrokerThatDoesNotAnswerIsNoAnswerAboutWhoIsSignedIn: an undecided trade is an error, never
// a quiet fall back to the machine, so a session is never given less authority than its person
// has because one call timed out. (The enrolment it would have signed goes to the same broker,
// so nothing is lost by failing here.)
func TestABrokerThatDoesNotAnswerIsNoAnswerAboutWhoIsSignedIn(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, func(int, url.Values) (int, map[string]any) {
		return 503, map[string]any{"error": "unavailable"}
	})
	rig.signIn(t, "ada@example.com")
	authority, err := rig.authority.Current(context.Background())
	if authority != nil {
		t.Fatalf("a broker that did not answer gave the authority %+v; want none", authority)
	}
	if err == nil || !strings.Contains(err.Error(), "ada@example.com") {
		t.Fatalf("a broker that did not answer must be an error naming whose sign-in it was: %v", err)
	}
}

// TestTwoPeopleOnOneBoxAreRefusedUntilToldWhich: the rule that stops a session acting as the
// wrong colleague. The box has two sign-ins of this user and nothing says which, so the
// authority refuses by name rather than picking one or quietly dropping to the machine, and
// AGENT_SECRETS_PERSON settles it.
func TestTwoPeopleOnOneBoxAreRefusedUntilToldWhich(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	rig.signIn(t, "ada@example.com")
	rig.signIn(t, "grace@example.com")

	authority, err := rig.authority.Current(context.Background())
	if authority != nil {
		t.Fatalf("with two people signed in the authority chose %+v; want a refusal", authority)
	}
	if err == nil || !strings.Contains(err.Error(), "ada@example.com") || !strings.Contains(err.Error(), "grace@example.com") ||
		!strings.Contains(err.Error(), PersonVar) {
		t.Fatalf("the refusal must name both people and the variable that settles it: %v", err)
	}

	rig.authority.Person = "grace@example.com"
	authority, err = rig.authority.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if authority == nil || authority.Operator != "grace@example.com" {
		t.Fatalf("%s named grace@example.com and the authority answered %+v", PersonVar, authority)
	}
}

// TestOneUsersSignInIsNeverAnothersAuthority: the store an authority reads is the one its own
// process was given — this user's key directory — so a sign-in in another user's directory, who
// has a helper of their own, is no authority of this one's.
func TestOneUsersSignInIsNeverAnothersAuthority(t *testing.T) {
	t.Parallel()
	ada := newSignInRig(t, nil)
	ada.signIn(t, "ada@example.com")

	grace := newSignInRig(t, nil)
	grace.signIn(t, "grace@example.com")

	authority, err := ada.authority.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if authority == nil || authority.Operator != "ada@example.com" {
		t.Fatalf("this user's authority is %+v; want ada@example.com's own sign-in", authority)
	}
	if ada.store.Dir == grace.store.Dir {
		t.Fatal("the two users' stores must be two directories for this test to mean anything")
	}
	records, err := ada.store.List()
	if err != nil || len(records) != 1 || records[0].Person != "ada@example.com" {
		t.Fatalf("this user's store holds %+v (%v); want ada@example.com's record alone", records, err)
	}
}

// TestAnAuthorityWithNoMachineIdentityTradesNothing: a person's trade presents the machine as
// its actor, so a box that proves no identity of its own can trade no sign-in at all. The
// helper builds no authority there; this is the guard against one built anyway.
func TestAnAuthorityWithNoMachineIdentityTradesNothing(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t, nil)
	rig.signIn(t, "ada@example.com")
	rig.authority.Machine = nil
	if _, err := rig.authority.Current(context.Background()); err == nil {
		t.Fatal("an authority with no machine identity must refuse rather than trade")
	}
}

// TestASignInsCredentialIsTradedBeforeItLapsesWhateverTheAccessTokensLife: the broker renews a
// sign-in's session only while its launcher credential is live, and the credential lasts an hour
// from each trade, while the access token lives BROKER_ACCESS_TOKEN_SECONDS, up to an hour too.
// agent-secrets-helper asks for the sign-in every SignInAskEvery (helper.Broker.keepSignIns),
// as this test does on a clock of its own, with the broker minting access tokens of an hour.
// Rows: every trade goes through, so no ask finds less than two asks' worth of the credential
// left; and every trade after the first fails, so the asks before the credential lapses each
// trade again, and the failure is said at WARN once the credential is due, naming when it expires.
// The broker here mints a credential of 40 minutes beside an access token of an hour, so the
// credential falls due, 25 minutes on (CredentialRenewBefore ahead of its expiry, later than its
// half life), before the access token's half life, 30 minutes on (renewalAt): the asks trade about
// every 25 minutes, and a failed trade is tried again at each ask from then until the credential
// lapses. A SignInAskEvery that leaves fewer than three asks in those 15 minutes fails here.
func TestASignInsCredentialIsTradedBeforeItLapsesWhateverTheAccessTokensLife(t *testing.T) {
	t.Parallel()
	const ask = SignInAskEvery
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "every trade goes through"},
		{name: "every trade after the first fails", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
			clock := func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}
			// expires is the credential's expiry at the broker, moved by each trade that lands.
			var expires time.Time
			trades, tradesWhileLive := 0, 0
			rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
				at := clock()
				mu.Lock()
				defer mu.Unlock()
				trades++
				if at.Before(expires) {
					tradesWhileLive++
				}
				if row.fails && n > 0 {
					return 503, map[string]any{"error": "unavailable"}
				}
				expires = at.Add(40 * time.Minute)
				return 200, map[string]any{
					"access_token": fmt.Sprintf("access-token-%d", n+1), "token_type": "DPoP", "expires_in": 3600,
					"credential_id": "credential-1", "credential_expires_at": expires.Format(time.RFC3339),
				}
			})
			logged := &logtest.Recorder{}
			rig.authority.Log = slog.New(logged)
			rig.authority.now = clock
			rig.signIn(t, "ada@example.com")

			least := time.Duration(1<<63 - 1)
			for range 36 { // three hours of asks
				mu.Lock()
				left := expires.Sub(now)
				lapsed := !expires.IsZero() && !now.Before(expires)
				mu.Unlock()
				if lapsed {
					break
				}
				if !expires.IsZero() {
					least = min(least, left)
				}
				if _, err := rig.authority.Current(context.Background()); err != nil {
					t.Fatalf("ask at %s: %v", clock().Format(time.TimeOnly), err)
				}
				mu.Lock()
				now = now.Add(ask)
				mu.Unlock()
			}
			mu.Lock()
			defer mu.Unlock()
			if !row.fails {
				if least < 2*ask {
					t.Fatalf("an ask found %s of the credential left; want two asks' worth (%s) at least, so a failed trade is tried again before it lapses", least, 2*ask)
				}
				if trades > 9 {
					t.Fatalf("three hours of asks made %d trades; want one about every 25 minutes, not one at every ask", trades)
				}
				return
			}
			if tradesWhileLive < 3 {
				t.Fatalf("the asks traded %d times while the credential was live; want the last three asks before it lapsed each to trade", tradesWhileLive)
			}
			warned := false
			for _, record := range logged.Records() {
				if record.Level != slog.LevelWarn {
					continue
				}
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "credential_expires_at" {
						warned = true
					}
					return true
				})
			}
			if !warned {
				t.Fatal("a failed trade with the credential due was not said at WARN with its credential_expires_at")
			}
		})
	}
}
