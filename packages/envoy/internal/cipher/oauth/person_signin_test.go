package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/oidc"
	"github.com/cybermonklabs/legion/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
)

const (
	signInMachine     = "example-fleet@example-project.iam.gserviceaccount.com"
	signInFleet       = "example-fleet"
	strangerMachine   = "example-stranger@example-project.iam.gserviceaccount.com"
	otherPersonDomain = "other.example"
	domainStranger    = "mallory@other.example"
	machineAudience   = "https://broker.example/machines"
)

type signInFixture struct {
	*exchangeFixture
	googleIssuer *oidctest.Issuer
	googleKey    *oidctest.Key
	issuer       string

	mu           sync.Mutex
	recorded     []oauth.PersonSignIn
	revoked      map[string]bool
	moved        map[string]bool
	otherAccount map[string]bool
	replaced     map[string]bool
}

func newSignInFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureAt(t, "")
}

func newSignInFixtureAt(t *testing.T, issuer string) *signInFixture {
	t.Helper()
	return newSignInFixtureAtWith(t, issuer, func(*oauth.Config) {})
}

func newSignInFixtureWith(t *testing.T, adjust func(*oauth.Config), changes ...func(*identities)) *signInFixture {
	t.Helper()
	return newSignInFixtureAtWith(t, "", adjust, changes...)
}

func newSignInFixtureAtWith(t *testing.T, iss string, adjust func(*oauth.Config), changes ...func(*identities)) *signInFixture {
	t.Helper()
	issuerOf := oidctest.New(t)
	googleKey := fixtureKey(t, "google-key")
	issuerOf.Publish(googleKey)
	googleKeys, err := oidc.NewKeys(context.Background(), issuerOf.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("Google keys: %v", err)
	}
	if iss == "" {
		iss = issuerOf.URL()
	}
	f := &signInFixture{googleIssuer: issuerOf, googleKey: googleKey, issuer: iss, revoked: map[string]bool{}, moved: map[string]bool{},
		otherAccount: map[string]bool{}, replaced: map[string]bool{}}
	signIns := append([]func(*identities){
		listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet}),
		func(id *identities) {
			id.googleIssuer = issuer{URL: iss, Audience: machineAudience, Keys: googleKeys}
			id.personAudience = deviceAudience
		},
	}, changes...)
	f.exchangeFixture = newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.MachineCredentials = recordCredential
		c.Exchange.PersonSignIns = f.record
		adjust(c)
	}, signIns...)
	f.warmKeys(t, map[string]string{iss: googleKey.KeyID()})
	return f
}

func (f *signInFixture) record(_ context.Context, in oauth.PersonSignIn) (oauth.SignInState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.replaced[in.Subject]:
		return oauth.SignInState{}, fmt.Errorf("%w: another account holds the address", oauth.ErrSignInSubjectReplaced)
	case f.revoked[in.Thumbprint]:
		return oauth.SignInState{}, fmt.Errorf("%w: the person revoked it", oauth.ErrSignInRevoked)
	case f.moved[in.Thumbprint]:
		return oauth.SignInState{}, fmt.Errorf("%w: it was made on another machine", oauth.ErrSignInMachineChanged)
	case f.otherAccount[in.Thumbprint]:
		return oauth.SignInState{}, fmt.Errorf("%w: another account made it", oauth.ErrSignInSubjectChanged)
	}
	f.recorded = append(f.recorded, in)
	return oauth.SignInState{}, nil
}

func (f *signInFixture) signIns() []oauth.PersonSignIn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]oauth.PersonSignIn(nil), f.recorded...)
}

func (f *signInFixture) revoke(t *testing.T, key *ecdsa.PrivateKey) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked[thumbprint(t, key)] = true
}

func (f *signInFixture) move(t *testing.T, key *ecdsa.PrivateKey) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moved[thumbprint(t, key)] = true
}

func (f *signInFixture) personToken(t *testing.T, login, audience string, verified any, domain string) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"iss":            f.issuer,
		"sub":            "109" + login,
		"aud":            audience,
		"iat":            now.Add(-time.Minute).Unix(),
		"exp":            now.Add(30 * time.Minute).Unix(),
		"email":          login,
		"email_verified": verified,
	}
	if domain != "" {
		claims["hd"] = domain
	}
	return f.googleIssuer.Mint(t, f.googleKey, claims)
}

func (f *signInFixture) machineToken(t *testing.T, account, audience string, verified any) string {
	t.Helper()
	now := time.Now()
	return f.googleIssuer.Mint(t, f.googleKey, map[string]any{
		"iss":            f.issuer,
		"sub":            "110" + account,
		"aud":            audience,
		"iat":            now.Add(-time.Minute).Unix(),
		"exp":            now.Add(30 * time.Minute).Unix(),
		"email":          account,
		"email_verified": verified,
	})
}

func signInForm(personToken, machineToken, session string) url.Values {
	form := exchangeForm(personToken, oauthwire.SubjectTokenTypePerson, session)
	form.Set("actor_token", machineToken)
	form.Set("actor_token_type", oauthwire.ActorTokenTypeMachine)
	return form
}

// If this test fails because it is brittle, delete it.
func TestAPersonSignedInOnAMachineExchangesForATokenNamingBoth(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	key := newKey(t)
	token := f.exchanged(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box-1"), key)

	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	for _, field := range []struct {
		name      string
		got, want any
		proves    string
	}{
		{"active", answer.Active, true, "the token the trade minted is live"},
		{"session", answer.Session, "ada-box-1", "the session the person asked to write under"},
		{"person", answer.Person, person, "the person whose own token was the subject"},
		{"machine", answer.Machine, signInMachine, "the machine whose token acted for them"},
		{"service", answer.Service, "", "no service: a sign-in's token names a person"},
		{"project_scope", answer.ProjectScope, oauthwire.ProjectScopePerson, "that the token acts as its person"},
		{"projects", len(answer.Projects), 0, "no project, which the trade asked for none of"},
		{"jkt", answer.Thumbprint, thumbprint(t, key), "the box key the request's proof presented"},
	} {
		if field.got != field.want {
			t.Errorf("introspection answered %s %v, want %v: it must name %s", field.name, field.got, field.want, field.proves)
		}
	}

	want := []oauth.PersonSignIn{{Person: person, Thumbprint: thumbprint(t, key), Machine: signInMachine, Issuer: f.googleIssuer.URL(), Subject: "109" + person,
		CredentialSubject: google.PersonSubject(person, signInMachine, thumbprint(t, key))}}
	if got := f.signIns(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("the exchange recorded %+v, want %+v: the first trade of a person and a box key is the sign-in, made by the account the person's token names", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInUnderGooglesSchemelessIssuerIsRecordedUnderTheCanonicalOne(t *testing.T) {
	t.Parallel()
	f := newSignInFixtureAt(t, "accounts.google.com")
	key := newKey(t)
	f.exchanged(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box-1"), key)
	want := oauth.PersonSignIn{Person: person, Thumbprint: thumbprint(t, key), Machine: signInMachine, Issuer: oidc.GoogleIssuer, Subject: "109" + person,
		CredentialSubject: google.PersonSubject(person, signInMachine, thumbprint(t, key))}
	if got := f.signIns(); len(got) != 1 || got[0] != want {
		t.Fatalf("a trade of a token issued by accounts.google.com recorded %+v, want %+v: the issuer as oidc.CanonicalIssuer spells it", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachTradeOfOneSignInRecordsTheSameKeyAndASecondBoxIsItsOwn(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	first, second := newKey(t), newKey(t)
	for _, c := range []struct {
		key     *ecdsa.PrivateKey
		session string
	}{{first, "ada-box-1"}, {first, "ada-box-1"}, {second, "ada-box-2"}} {
		f.exchanged(t, signInForm(
			f.personToken(t, person, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true),
			c.session), c.key)
	}
	got := f.signIns()
	want := []oauth.PersonSignIn{
		{Person: person, Thumbprint: thumbprint(t, first), Machine: signInMachine, Issuer: f.googleIssuer.URL(), Subject: "109" + person,
			CredentialSubject: google.PersonSubject(person, signInMachine, thumbprint(t, first))},
		{Person: person, Thumbprint: thumbprint(t, first), Machine: signInMachine, Issuer: f.googleIssuer.URL(), Subject: "109" + person,
			CredentialSubject: google.PersonSubject(person, signInMachine, thumbprint(t, first))},
		{Person: person, Thumbprint: thumbprint(t, second), Machine: signInMachine, Issuer: f.googleIssuer.URL(), Subject: "109" + person,
			CredentialSubject: google.PersonSubject(person, signInMachine, thumbprint(t, second))},
	}
	if len(got) != len(want) {
		t.Fatalf("the exchange recorded %d sign-ins, want %d: every trade names the key it proved", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sign-in %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARevokedSignInIsRefusedAndNamesTheSignInCommand(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	revoked, kept := newKey(t), newKey(t)
	trade := func(key *ecdsa.PrivateKey, session string) (int, map[string]any) {
		return f.exchange(t, signInForm(
			f.personToken(t, person, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true),
			session), key)
	}
	f.exchanged(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box-1"), revoked)
	f.revoke(t, revoked)

	status, body := trade(revoked, "ada-box-1")
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("the revoked box's trade = %d %v, want 400 invalid_grant and no access token", status, body)
	}
	for _, names := range []string{"agent-secrets login", person} {
		if !strings.Contains(description, names) {
			t.Errorf("the refusal reads %q, which does not name %q", description, names)
		}
	}
	if status, body := trade(kept, "ada-box-2"); status != http.StatusOK {
		t.Fatalf("the person's other box = %d %v, want 200: revoking one sign-in leaves the others working", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInsKeyPresentedFromAnotherMachineIsRefusedAndNamesTheSignInCommand(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	key := newKey(t)
	f.exchanged(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box-1"), key)
	f.move(t, key)

	status, body := f.exchange(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box-1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("a sign-in's key from another machine = %d %v, want 400 invalid_grant and no access token", status, body)
	}
	description, _ := body["error_description"].(string)
	for _, names := range []string{"agent-secrets login", "another machine"} {
		if !strings.Contains(description, names) {
			t.Errorf("the refusal reads %q, which does not name %q", description, names)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestATradeByAnotherOrAReplacedAccountIsRefusedSayingWhich(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	key := newKey(t)
	trade := func() (int, map[string]any) {
		return f.exchange(t, signInForm(
			f.personToken(t, person, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true),
			"ada-box-1"), key)
	}
	f.mu.Lock()
	f.otherAccount[thumbprint(t, key)] = true
	f.mu.Unlock()
	status, body := trade()
	changed, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("a box key another account signed in with = %d %v, want 400 invalid_grant and no access token", status, body)
	}
	for _, names := range []string{"agent-secrets login", "another Google account"} {
		if !strings.Contains(changed, names) {
			t.Errorf("the refusal reads %q, which does not name %q", changed, names)
		}
	}

	f.mu.Lock()
	f.replaced["109"+person] = true
	f.mu.Unlock()
	status, body = trade()
	replaced, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("a replaced account's trade = %d %v, want 400 invalid_grant and no access token", status, body)
	}
	for _, names := range []string{person, "no longer holds", "another account holds that address now"} {
		if !strings.Contains(replaced, names) {
			t.Errorf("the refusal reads %q, which does not name %q", replaced, names)
		}
	}
	if strings.Contains(replaced, "agent-secrets login") {
		t.Errorf("the refusal reads %q, which sends the person to sign in again, and that account's sign-in fixes nothing", replaced)
	}
	if got := f.signIns(); len(got) != 0 {
		t.Errorf("the refused trades recorded %+v, want nothing", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInTradeIsRefusedWhatItCannotDecide(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	key := newKey(t)
	said := map[string]string{}
	for _, c := range []struct {
		name   string
		form   url.Values
		code   string
		says   string
		proves string
	}{
		{
			name: "a person of another Workspace domain",
			form: signInForm(f.personToken(t, domainStranger, deviceAudience, true, otherPersonDomain),
				f.machineToken(t, signInMachine, machineAudience, true), "ada-box"),
			code: "invalid_request", says: domainStranger,
			proves: "the domain comes from the hd claim, which BROKER_SIGNIN_DOMAIN must equal",
		},
		{
			name: "a person's address Google has not verified",
			form: signInForm(f.personToken(t, person, deviceAudience, false, signInDomain),
				f.machineToken(t, signInMachine, machineAudience, true), "ada-box"),
			code: "invalid_request", says: "email_verified",
			proves: "the broker checks email_verified itself, since a token for an address nobody verified proves no person",
		},
		{
			name: "a person's token minted for the machines' audience",
			form: signInForm(f.personToken(t, person, machineAudience, true, signInDomain),
				f.machineToken(t, signInMachine, machineAudience, true), "ada-box"),
			code: "invalid_request", says: deviceAudience,
			proves: "a person's token is spendable only at the device-flow client's audience",
		},
		{
			name: "a machine's token minted for the device client's audience",
			form: signInForm(f.personToken(t, person, deviceAudience, true, signInDomain),
				f.machineToken(t, signInMachine, deviceAudience, true), "ada-box"),
			code: "invalid_request", says: machineAudience,
			proves: "the actor token is held to the audience a machine's own token carries",
		},
		{
			name: "an actor token of an account no entry lists",
			form: signInForm(f.personToken(t, person, deviceAudience, true, signInDomain),
				f.machineToken(t, strangerMachine, machineAudience, true), "ada-box"),
			code: "invalid_request", says: strangerMachine,
			proves: "a person signs in only from a box the deployment lists",
		},
		{
			name: "no actor token at all",
			form: exchangeForm(f.personToken(t, person, deviceAudience, true, signInDomain),
				oauthwire.SubjectTokenTypePerson, "ada-box"),
			code: "invalid_request", says: "actor",
			proves: "a person's token alone says nothing about which box is asking",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := f.exchange(t, c.form, key)
			description, _ := body["error_description"].(string)
			if status != http.StatusBadRequest || body["error"] != c.code || body["access_token"] != nil {
				t.Fatalf("that trade = %d %v, want 400 %s and no access token: %s", status, body, c.code, c.proves)
			}
			if !strings.Contains(description, c.says) {
				t.Fatalf("the refusal reads %q, which does not carry %q: %s", description, c.says, c.proves)
			}
			said[c.name] = description
		})
	}
	for name, text := range said {
		for other, otherText := range said {
			if name != other && text == otherText {
				t.Errorf("the refusals of %s and of %s read alike: %q", name, other, text)
			}
		}
	}
	if got := f.signIns(); len(got) != 0 {
		t.Errorf("a refused trade recorded %+v, want nothing: a sign-in is written only for a trade the policy answered", got)
	}
}

func TestAnES384DPoPProofIsRefusedAtTheTokenEndpoint(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	form := func() url.Values {
		return signInForm(f.personToken(t, person, deviceAudience, true, signInDomain),
			f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	before := f.tokenRows(t)
	status, body := f.postWithHeaders(t, form(), http.Header{"DPoP": {signedProofWith(t, jose.ES384, p384, http.MethodPost, f.url+"/token")}})
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "unexpected signature algorithm 'ES384'")
	if after := f.tokenRows(t); after != before {
		t.Errorf("the refused trade left %d access tokens, want the %d there were", after, before)
	}
	if got := f.signIns(); len(got) != 0 {
		t.Errorf("the refused trade recorded %+v, want nothing", got)
	}
	f.exchanged(t, form(), newKey(t))
}

// If this test fails because it is brittle, delete it.
func TestABrokerWithNoDeviceAudienceRegistersNeitherSignInType(t *testing.T) {
	t.Parallel()
	f := newSignInFixtureWith(t, func(*oauth.Config) {}, func(id *identities) { id.personAudience = "" })
	key := newKey(t)
	status, body := f.exchange(t, signInForm(
		f.personToken(t, person, deviceAudience, true, signInDomain),
		f.machineToken(t, signInMachine, machineAudience, true),
		"ada-box"), key)
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("the trade = %d %v, want 400 invalid_request: a broker told about no device audience takes no person's token", status, body)
	}
	if !strings.Contains(description, oauthwire.SubjectTokenTypePerson) {
		t.Errorf("the refusal reads %q, which does not name the type it refuses", description)
	}
}

func recordCredential(ctx context.Context, cred oauth.MachineCredential) (string, error) {
	tx, ok := oauthstore.TxFrom(ctx)
	if !ok {
		return "", errors.New("the credential is minted in the exchange's transaction")
	}
	subjects, err := identities{}.build()
	if err != nil {
		return "", err
	}
	id, err := (&enroll.Service{Subjects: subjects, Skew: time.Minute}).IssueTokenLoginTx(ctx, tx, enroll.TokenLogin{
		Subject: cred.Subject, Service: cred.Service, Host: cred.Host, Operator: cred.Operator,
		TokenExpires: cred.Expires, Thumbprint: cred.Thumbprint, JWK: cred.JWK, Expires: cred.Expires,
	})
	if enroll.KeyHeld(err) {
		return "", fmt.Errorf("%w: %v", oauth.ErrMachineKeyTaken, err)
	}
	if errors.Is(err, enroll.ErrKeyBindsReadToken) {
		return "", fmt.Errorf("%w: %v", oauth.ErrMachineKeyBindsReadToken, err)
	}
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func realSignIns(t testing.TB) oauth.PersonSignIns {
	t.Helper()
	enrollments, err := enroll.New(&enroll.Service{}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	return enrollments.PersonSignIns(true)
}

const approveBoxSession = "box-approve"

func newApproveSignInFixture(t *testing.T) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.PersonSignIns = realSignIns(t) })
}

func (f *signInFixture) approveTrade(t *testing.T, box *ecdsa.PrivateKey, ask bool) (int, map[string]any) {
	t.Helper()
	form := f.personTrade(t, approveBoxSession)
	if ask {
		form.Set(oauthwire.FormApprove, "true")
	}
	return f.exchange(t, form, box)
}

func approveRequestOf(t *testing.T, body map[string]any, state string) map[string]any {
	t.Helper()
	request, ok := body[oauthwire.ExtraApproveRequest].(map[string]any)
	if !ok || request["state"] != state {
		t.Fatalf("approve_request = %v, want state %q", body[oauthwire.ExtraApproveRequest], state)
	}
	return request
}

func stateOnly(t *testing.T, body map[string]any, state string) {
	t.Helper()
	if request := approveRequestOf(t, body, state); len(request) != 1 {
		t.Fatalf("later approve_request = %v, want only state %q", request, state)
	}
}

func assertSignInScopes(t *testing.T, f *signInFixture, token, projectScope, scope string) oauthwire.Introspection {
	t.Helper()
	answer := f.introspected(t, token)
	if !answer.Active || answer.Person != person || answer.ProjectScope != projectScope ||
		(answer.Scope != scope && !(scope == "person approve" && answer.Scope == "approve person")) {
		t.Fatalf("introspection = %+v, want active for %s, project scope %q and scope %q", answer, person, projectScope, scope)
	}
	return answer
}

func assertPersonAlone(t *testing.T, f *signInFixture, status int, body map[string]any) {
	t.Helper()
	token := accessTokenOf(t, status, body)
	if scope := body["scope"]; scope != nil && scope != "" {
		t.Errorf("token response scope = %v, want no OAuth scope", scope)
	}
	assertSignInScopes(t, f, token, oauthwire.ProjectScopePerson, "")
}

func assertApproveRequestCount(t *testing.T, f *signInFixture, want int) {
	t.Helper()
	if got := f.count(t, "person_signin_approve_requests"); got != want {
		t.Errorf("approve request rows = %d, want %d", got, want)
	}
}

func (f *signInFixture) decideApproveRequest(t *testing.T, box *ecdsa.PrivateKey, approve bool) {
	t.Helper()
	status, body := f.approveTrade(t, box, true)
	accessTokenOf(t, status, body)
	opening := approveRequestOf(t, body, oauthwire.ApproveRequestPending)
	code, ok := opening["code"].(string)
	if !ok || code == "" {
		t.Fatalf("opening approve_request has no code: %v", opening)
	}
	ctx := t.Context()
	request, err := f.enrollments().Store.LookupSignInApprove(ctx, code)
	if err != nil {
		t.Fatalf("LookupSignInApprove: %v", err)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	want := oauthwire.ApproveRequestRefused
	if approve {
		want = oauthwire.ApproveRequestApproved
	}
	if state, err := store.DecideSignInApproveTx(ctx, tx, request.ID, person, code, approve, nil); err != nil || state != want {
		t.Fatalf("DecideSignInApproveTx = %q, %v, want %q", state, err, want)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApproveSignInsFirstTradeOpensOneRequestAndMintsPersonAlone(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	started := time.Now().Truncate(time.Second)
	status, body := f.approveTrade(t, box, true)
	finished := time.Now()
	assertPersonAlone(t, f, status, body)
	opening := approveRequestOf(t, body, oauthwire.ApproveRequestPending)
	if scope, present := body["scope"]; present {
		t.Errorf("opening token response scope = %v, want no scope member", scope)
	}
	code, _ := opening["code"].(string)
	if !regexp.MustCompile(`^[ABCDEFGHJKLMNPQRSTUVWXYZ23456789]{4}-[ABCDEFGHJKLMNPQRSTUVWXYZ23456789]{4}$`).MatchString(code) {
		t.Errorf("opening code = %q, want XXXX-XXXX in the user code alphabet", code)
	}
	expiry, _ := opening["expires_at"].(string)
	expiresAt, err := time.Parse(time.RFC3339, expiry)
	if err != nil || expiresAt.Before(started.Add(time.Hour)) || expiresAt.After(finished.Add(time.Hour)) {
		t.Errorf("expires_at = %q, want RFC 3339 one hour after the trade", expiry)
	}
	if len(opening) != 4 || opening["verification_uri"] != f.provider.VerificationURL() {
		t.Errorf("opening approve_request = %v, want state, code, expiry and the broker's verification URI %q", opening, f.provider.VerificationURL())
	}
	assertApproveRequestCount(t, f, 1)
	request, err := f.enrollments().Store.LookupSignInApprove(t.Context(), code)
	if err != nil {
		t.Fatalf("LookupSignInApprove: %v", err)
	}
	if request.Person != person || request.Thumbprint != thumbprint(t, box) || request.MachineAccount != signInMachine ||
		request.State != oauthwire.ApproveRequestPending || request.ExpiresAt.Sub(request.CreatedAt) != time.Hour ||
		!expiresAt.Equal(request.ExpiresAt.Truncate(time.Second)) {
		t.Errorf("stored request = %+v, want pending for the person, box key and machine, with the opening answer's expiry", request)
	}
}

// If this test fails because it is brittle, delete it.
func TestALaterTradeOfAPendingRequestAnswersItsStateAndNoCode(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	status, body := f.approveTrade(t, box, true)
	accessTokenOf(t, status, body)
	status, body = f.approveTrade(t, box, false)
	assertPersonAlone(t, f, status, body)
	stateOnly(t, body, oauthwire.ApproveRequestPending)
	assertApproveRequestCount(t, f, 1)
}

func TestATradeWithoutTheFlagOpensNoRequestAndAnswersNone(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	status, body := f.approveTrade(t, newKey(t), false)
	assertPersonAlone(t, f, status, body)
	if _, present := body[oauthwire.ExtraApproveRequest]; present {
		t.Fatalf("unflagged first trade answered approve_request = %v, want no member", body[oauthwire.ExtraApproveRequest])
	}
	assertApproveRequestCount(t, f, 0)
}

func TestAConfirmedSignInMintsPersonApproveWithOrWithoutTheFlag(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	f.decideApproveRequest(t, box, true)
	for _, row := range []struct {
		name string
		ask  bool
	}{{"without flag", false}, {"with flag", true}} {
		t.Run(row.name, func(t *testing.T) {
			status, body := f.approveTrade(t, box, row.ask)
			token := accessTokenOf(t, status, body)
			if body["scope"] != "person approve" {
				t.Errorf("token response scope = %v, want person approve", body["scope"])
			}
			assertSignInScopes(t, f, token, oauthwire.ProjectScopePerson, "person approve")
			stateOnly(t, body, oauthwire.ApproveRequestApproved)
			assertApproveRequestCount(t, f, 1)
		})
	}
}

func TestAReadTradeOfAConfirmedSignInHoldsReadPersonAndNoApprove(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box, holder := newKey(t), newKey(t)
	f.decideApproveRequest(t, box, true)
	trade := narrowingTrade{form: f.personTrade(t, approveBoxSession), key: box, holder: holder}
	status, body := f.send(t, trade, oauthwire.ScopeRead, "")
	token := accessTokenOf(t, status, body)
	if body["scope"] != "read person" {
		t.Errorf("token response scope = %v, want read person", body["scope"])
	}
	answer := assertSignInScopes(t, f, token, oauthwire.ProjectScopeReadPerson, "read person")
	if answer.Thumbprint != thumbprint(t, holder) {
		t.Errorf("read token key = %q, want the holder's key", answer.Thumbprint)
	}
	stateOnly(t, body, oauthwire.ApproveRequestApproved)
}

func TestASignInWhoseRequestWasRefusedOrExpiredMintsPersonAlone(t *testing.T) {
	t.Parallel()
	for _, state := range []string{oauthwire.ApproveRequestRefused, oauthwire.ApproveRequestExpired} {
		t.Run(state, func(t *testing.T) {
			f := newApproveSignInFixture(t)
			box := newKey(t)
			if state == oauthwire.ApproveRequestRefused {
				f.decideApproveRequest(t, box, false)
			} else {
				status, body := f.approveTrade(t, box, false)
				accessTokenOf(t, status, body)
				if _, err := f.pool.Exec(t.Context(), `insert into person_signin_approve_requests
					(id, person, thumbprint, code, created_at, expires_at)
					values (repeat('a', 64), $1, $2, 'ABCD-EFGH', now() - interval '2 hours', now() - interval '1 hour')`,
					person, thumbprint(t, box)); err != nil {
					t.Fatalf("seed an expired request: %v", err)
				}
			}
			for _, row := range []struct {
				name string
				ask  bool
			}{{"without flag", false}, {"with flag", true}} {
				t.Run(row.name, func(t *testing.T) {
					status, body := f.approveTrade(t, box, row.ask)
					assertPersonAlone(t, f, status, body)
					stateOnly(t, body, state)
					assertApproveRequestCount(t, f, 1)
				})
			}
		})
	}
}

func TestTheFlagOnAPendingRequestWritesNoSecondOneAndMintsPersonAlone(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	status, body := f.approveTrade(t, box, true)
	accessTokenOf(t, status, body)
	status, body = f.approveTrade(t, box, true)
	assertPersonAlone(t, f, status, body)
	stateOnly(t, body, oauthwire.ApproveRequestPending)
	assertApproveRequestCount(t, f, 1)
}

// If this test fails because it is brittle, delete it.
func TestTheFlagOnASignInMadeWithoutItIsRefused(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	status, body := f.approveTrade(t, box, false)
	accessTokenOf(t, status, body)
	before := f.tokenRows(t)
	status, body = f.approveTrade(t, box, true)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "without --approve")
	description, _ := body["error_description"].(string)
	if !strings.Contains(description, "agent-secrets login --approve") || !strings.Contains(description, "new box key") {
		t.Errorf("error description = %q, want the command and why it needs a new box key", description)
	}
	if got := f.tokenRows(t); got != before {
		t.Errorf("access tokens after refused trade = %d, want %d", got, before)
	}
	assertApproveRequestCount(t, f, 0)
}

// If this test fails because it is brittle, delete it.
func TestTheFlagBesideAnythingButAPersonsOrdinaryTradeIsRefused(t *testing.T) {
	t.Parallel()
	f := newNarrowingFixture(t, func(c *oauth.Config) {
		c.Exchange.PersonSignIns = realSignIns(t)
		c.Approve = approveSettings()
	})
	for _, row := range []struct {
		name, kind, scope, flag, code, hint string
		placeholder                         bool
		repeated                            bool
	}{
		{name: "Kubernetes", kind: "pod-entry", flag: "true", hint: "person"},
		{name: "GitHub", kind: "workflow-entry", flag: "true", hint: "person"},
		{name: "Google machine", kind: "google-identity-no-person", flag: "true", hint: "person"},
		{name: "access token", kind: "machine-login", flag: "true", hint: "person"},
		{name: "read", kind: "person-sign-in", flag: "true", scope: oauthwire.ScopeRead, hint: "read"},
		{name: "placeholder", flag: "true", placeholder: true, hint: "placeholder"},
		{name: "false value", flag: "false", hint: "approve=true"},
		{name: "empty value", hint: "approve=true"},
		{name: "conflicting values", flag: "true", repeated: true, hint: "approve=true"},
		{name: "OAuth scope instead", scope: oauthwire.ScopeApprove, code: "invalid_scope", hint: oauthwire.ScopeApprove},
	} {
		t.Run(row.name, func(t *testing.T) {
			var trade narrowingTrade
			if row.kind != "" {
				trade = narrowingRows[row.kind].trade(t, f)
			} else {
				trade = narrowingTrade{form: f.personTrade(t, approveBoxSession), key: newKey(t)}
			}
			code := row.code
			if code == "" {
				code = "invalid_request"
				trade.form.Set(oauthwire.FormApprove, row.flag)
				if row.repeated {
					trade.form.Add(oauthwire.FormApprove, "false")
				}
			}
			if row.placeholder {
				trade.form.Set("requested_token_type", oauthwire.TokenTypeProxyPlaceholder)
			}
			before, signIns := f.tokenRows(t), f.count(t, "person_signins")
			grants := f.count(t, "approve_grants")
			status, body := f.send(t, trade, row.scope, "")
			refusedSaying(t, status, body, http.StatusBadRequest, code, row.hint)
			if got := f.tokenRows(t); got != before {
				t.Errorf("access tokens after refused trade = %d, want %d", got, before)
			}
			if got := f.count(t, "person_signins"); got != signIns {
				t.Errorf("sign-ins after refused trade = %d, want %d", got, signIns)
			}
			if got := f.count(t, "approve_grants"); got != grants {
				t.Errorf("approve grants after refused trade = %d, want %d", got, grants)
			}
			assertApproveRequestCount(t, f, 0)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestABrokerWithNoDeviceGrantRefusesTheFlag(t *testing.T) {
	t.Parallel()
	f := newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.PersonSignIns = realSignIns(t)
		c.VerificationURL = ""
	})
	status, body := f.approveTrade(t, newKey(t), true)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "device grant")
	if tokens, signIns := f.tokenRows(t), f.count(t, "person_signins"); tokens != 0 || signIns != 0 {
		t.Errorf("refused trade wrote %d access tokens and %d sign-ins, want none", tokens, signIns)
	}
	assertApproveRequestCount(t, f, 0)
}

// If this test fails because it is brittle, delete it.
func TestAPendingSignInRevokedRefusesItsNextTradeNamingTheSignInCommand(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	status, body := f.approveTrade(t, box, true)
	accessTokenOf(t, status, body)
	approveRequestOf(t, body, oauthwire.ApproveRequestPending)
	f.revokeSignIn(t, box)
	before := f.tokenRows(t)
	status, body = f.approveTrade(t, box, false)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "agent-secrets login")
	if got := f.tokenRows(t); got != before {
		t.Errorf("access tokens after refused trade = %d, want %d", got, before)
	}
}

func TestRevokingAConfirmedSignInEndsItsApproveTokens(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	f.decideApproveRequest(t, box, true)
	status, body := f.approveTrade(t, box, false)
	token := accessTokenOf(t, status, body)
	assertSignInScopes(t, f, token, oauthwire.ProjectScopePerson, "person approve")
	f.revokeSignIn(t, box)
	if answer := f.introspected(t, token); answer.Active {
		t.Errorf("the revoked sign-in's approve token introspects live: %+v", answer)
	}
	before := f.tokenRows(t)
	status, body = f.approveTrade(t, box, false)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "revoked")
	if got := f.tokenRows(t); got != before {
		t.Errorf("access tokens after refused trade = %d, want %d", got, before)
	}
}

// If this test fails because it is brittle, delete it.
func TestAConfirmedSignInsTokenIsAdmittedByEveryVerifier(t *testing.T) {
	t.Parallel()
	f := newApproveSignInFixture(t)
	box := newKey(t)
	f.decideApproveRequest(t, box, true)
	status, body := f.approveTrade(t, box, false)
	token := accessTokenOf(t, status, body)
	answer := assertSignInScopes(t, f, token, oauthwire.ProjectScopePerson, "person approve")
	caller, err := ciphertoken.SessionCaller(answer)
	if err != nil || caller.Person != person || !caller.Approve || caller.ApproveOnly {
		t.Errorf("SessionCaller = %+v, %v, want a caller for %s with Approve true and ApproveOnly false", caller, err, person)
	}

	broker := ciphertokentest.NewStubBroker(t)
	broker.Says(token, answer)
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("example-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:   []string{"https://dispatch.example"},
		Replay:    unusedProofs{},
		Address:   func(r *http.Request) string { return r.RemoteAddr },
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("ciphertoken.New: %v", err)
	}
	caller = liveCaller(t, verifier, token)
	if caller.Person != person || !caller.Approve || caller.ApproveOnly {
		t.Errorf("Verifier.LiveUntil = %+v, want a caller for %s with Approve true and ApproveOnly false", caller, person)
	}
}

func (f *fixture) enrollments() *enroll.Service {
	return f.enrolled
}

func (f *signInFixture) revokeSignIn(t *testing.T, box *ecdsa.PrivateKey) {
	t.Helper()
	id := recordSignIn(t, f, person, thumbprint(t, box), signInMachine)
	if _, err := f.enrollments().RevokePersonSignIn(context.Background(), id, person, ""); err != nil {
		t.Fatalf("RevokePersonSignIn: %v", err)
	}
}

func signedProof(t *testing.T, key *ecdsa.PrivateKey, htm, htu string) string {
	t.Helper()
	return signedProofWith(t, jose.ES256, key, htm, htu)
}

// signedProofWith is signedProof signed with alg, which key's curve must fit.
func signedProofWith(t *testing.T, alg jose.SignatureAlgorithm, key *ecdsa.PrivateKey, htm, htu string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"jti": uuid.NewString(), "htm": htm, "htu": htu, "iat": time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

// If this test fails because it is brittle, delete it.
func TestAReadTradeBindsItsTokenToTheHoldersKey(t *testing.T) {
	t.Parallel()
	f := newNarrowingFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	tokenURL := f.url + "/token"
	box, holder := newKey(t), newKey(t)
	status, body := f.exchange(t, f.personTrade(t, narrowedBoxSession), box)
	accessTokenOf(t, status, body)
	credential, _ := body[oauthwire.ExtraCredentialID].(string)
	readTrade := func(headers http.Header) (int, map[string]any) {
		form := f.personTrade(t, narrowedBoxSession)
		form.Set("scope", oauthwire.ScopeRead)
		return f.postWithHeaders(t, form, headers)
	}
	spent := dpopProof(t, holder, tokenURL)
	status, body = readTrade(http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {spent}})
	token := accessTokenOf(t, status, body)
	answer := f.introspected(t, token)
	if answer.Thumbprint != thumbprint(t, holder) || answer.Person != person {
		t.Errorf("the read token introspects with jkt %q for %q, want the holder's key %q and %s", answer.Thumbprint, answer.Person, thumbprint(t, holder), person)
	}
	var stored, session, named string
	if err := f.pool.QueryRow(ctx, `select jwk_thumbprint, request #>> '{session,jwk_thumbprint}', coalesce(credential_id::text, '')
		from oauth_narrowed_access_tokens`).Scan(&stored, &session, &named); err != nil {
		t.Fatalf("read the read token's row: %v", err)
	}
	if stored != thumbprint(t, holder) || session != stored || named != credential {
		t.Errorf("the read token's row is bound to %q (its session to %q) and names the credential %q, want the holder's key %q and the sign-in's credential %q",
			stored, session, named, thumbprint(t, holder), credential)
	}

	for _, c := range []struct {
		name       string
		headers    http.Header
		code, says string
	}{
		{"with no DPoP-Holder", http.Header{"DPoP": {dpopProof(t, box, tokenURL)}},
			"invalid_request", "A person's read trade sends a DPoP-Holder proof"},
		{"with its DPoP proof signed by the holder key and no proof by the box key",
			http.Header{"DPoP": {dpopProof(t, holder, tokenURL)}, oauthwire.HeaderDPoPHolder: {dpopProof(t, newKey(t), tokenURL)}},
			"invalid_grant", "holds no launcher credential yet"},
		{"with a holder proof signed by the box key", http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {dpopProof(t, box, tokenURL)}},
			"invalid_request", "The DPoP-Holder proof is signed with the key the DPoP proof is signed with"},
		{"with a holder proof of another method", http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {signedProof(t, newKey(t), http.MethodGet, tokenURL)}},
			"invalid_request", "The DPoP-Holder proof was refused"},
		{"with a holder proof of another URL", http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {signedProof(t, newKey(t), http.MethodPost, f.url+"/other")}},
			"invalid_request", "The DPoP-Holder proof was refused"},
		{"with a holder proof replayed", http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {spent}},
			"invalid_request", "The DPoP-Holder proof was refused"},
	} {
		t.Run("a person's read trade "+c.name, func(t *testing.T) {
			before := f.tokenRows(t)
			status, body := readTrade(c.headers)
			refusedSaying(t, status, body, http.StatusBadRequest, c.code, c.says)
			if after := f.tokenRows(t); after != before {
				t.Errorf("the refused trade left %d access tokens, want the %d there were", after, before)
			}
		})
	}

	t.Run("a machine login's read trade binds the holder's key, and without one is refused", func(t *testing.T) {
		machine := newKey(t)
		subject := f.devBoxTokenOf(t, machine, person, f.credentialOn(t, machine))
		trade := narrowingTrade{form: exchangeForm(subject, oauthwire.SubjectTokenTypeAccessToken, narrowedDevBoxSession), key: machine}
		before := f.tokenRows(t)
		status, body := f.send(t, trade, oauthwire.ScopeRead, "")
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "signs launcher proofs")
		if after := f.tokenRows(t); after != before {
			t.Errorf("the refused trade left %d access tokens, want the %d there were", after, before)
		}
		trade.holder = newKey(t)
		status, body = f.send(t, trade, oauthwire.ScopeRead, "")
		if answer := f.introspected(t, accessTokenOf(t, status, body)); answer.Thumbprint != thumbprint(t, trade.holder) {
			t.Errorf("the machine login's read token is bound to %q, want the holder's key %q", answer.Thumbprint, thumbprint(t, trade.holder))
		}
	})

	t.Run("a DPoP-Holder on a trade that asks for no scope is refused", func(t *testing.T) {
		before := f.tokenRows(t)
		status, body := f.postWithHeaders(t, f.personTrade(t, narrowedBoxSession),
			http.Header{"DPoP": {dpopProof(t, box, tokenURL)}, oauthwire.HeaderDPoPHolder: {dpopProof(t, newKey(t), tokenURL)}})
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oauthwire.HeaderDPoPHolder)
		if after := f.tokenRows(t); after != before {
			t.Errorf("the refused trade left %d access tokens, want the %d there were", after, before)
		}
	})

	f.revokeSignIn(t, box)
	if answer := f.introspected(t, token); answer.Active {
		t.Errorf("the read token introspects live after its sign-in was revoked: %+v", answer)
	}
}

func postTokenWith(tokenURL string, form url.Values, headers http.Header) tokenAnswer {
	req, err := http.NewRequest(http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenAnswer{err: err}
	}
	req.Header = headers.Clone()
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return tokenAnswer{err: err}
	}
	defer resp.Body.Close()
	answer := tokenAnswer{status: resp.StatusCode}
	answer.err = json.NewDecoder(resp.Body).Decode(&answer.body)
	return answer
}

func blockedPID(t *testing.T, f *fixture, blocker uint32, like string) uint32 {
	t.Helper()
	var pid int32
	if err := f.pool.QueryRow(context.Background(), `select pid from pg_stat_activity
		where $1 = any(pg_blocking_pids(pid)) and query like $2 limit 1`, int32(blocker), like).Scan(&pid); err != nil {
		t.Fatalf("find the backend waiting on %d: %v", blocker, err)
	}
	return uint32(pid)
}

// If this test fails because it is brittle, delete it.
func TestANarrowedTokenEndsWithWhatItWasTradedFrom(t *testing.T) {
	t.Parallel()
	f := newNarrowingFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	machineRead := func(t *testing.T) (token, credential, subject string) {
		t.Helper()
		machine := newKey(t)
		credential = f.newCredential(t)
		subject = f.devBoxTokenOf(t, machine, person, credential)
		status, body := f.send(t, narrowingTrade{form: exchangeForm(subject, oauthwire.SubjectTokenTypeAccessToken, narrowedDevBoxSession), key: machine, holder: newKey(t)},
			oauthwire.ScopeRead, "")
		token = accessTokenOf(t, status, body)
		if !f.introspected(t, token).Active {
			t.Fatal("the narrowed token is not live as it is minted")
		}
		return token, credential, subject
	}
	inTx := func(t *testing.T, write func(pgx.Tx) error) {
		t.Helper()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := write(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	notLive := func(t *testing.T, token, after string) {
		t.Helper()
		if answer := f.introspected(t, token); answer.Active {
			t.Fatalf("the narrowed token introspects live after %s: %+v", after, answer)
		}
	}
	t.Run("a machine login's, once its subject token is revoked", func(t *testing.T) {
		token, _, subject := machineRead(t)
		req := httptest.NewRequest(http.MethodPost, "/revoke", strings.NewReader(url.Values{
			"token": {subject}, "token_type_hint": {"access_token"}, "client_id": {oauthwire.ClientID},
		}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		f.provider.Revoke(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("revoking the machine login's token = %d %s", recorder.Code, recorder.Body)
		}
		notLive(t, token, "its subject token was revoked")
	})
	t.Run("a machine login's, once its credential is ended", func(t *testing.T) {
		token, credential, _ := machineRead(t)
		inTx(t, func(tx pgx.Tx) error { return f.enrollments().RevokeReusedCredential(ctx, tx, credential) })
		notLive(t, token, "its credential was revoked")
	})
	t.Run("a machine login's, once its subject expires", func(t *testing.T) {
		token, credential, _ := machineRead(t)
		if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set expires_at = now() - interval '1 second' where credential_id = $1`, credential); err != nil {
			t.Fatal(err)
		}
		notLive(t, token, "its subject expired")
	})
	t.Run("a machine login's, once an older build ends its credential", func(t *testing.T) {
		token, credential, _ := machineRead(t)
		inTx(t, func(tx pgx.Tx) error { _, err := oauthstore.EndCredential(ctx, tx, credential); return err })
		notLive(t, token, "the statement an older replica runs ended its credential's tokens")
	})
	t.Run("a person's, once the sign-in is revoked", func(t *testing.T) {
		tr := narrowingRows["person-sign-in"].trade(t, f)
		status, body := f.send(t, tr, oauthwire.ScopeRead, "")
		token := accessTokenOf(t, status, body)
		f.revokeSignIn(t, tr.key)
		notLive(t, token, "its sign-in was revoked")
	})
	t.Run("a person's, whose trade commits while the revoke waits on the sign-in's row", func(t *testing.T) {
		g := newNarrowingFixture(t, func(c *oauth.Config) { c.Exchange.PersonSignIns = realSignIns(t) })
		box := newKey(t)
		g.exchanged(t, g.personTrade(t, narrowedBoxSession), box)
		var signIn string
		if err := g.pool.QueryRow(ctx, `select id::text from person_signins where thumbprint = $1`, thumbprint(t, box)).Scan(&signIn); err != nil {
			t.Fatalf("read the sign-in's row: %v", err)
		}
		holder, err := g.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `lock table oauth_narrowed_access_tokens in share mode`); err != nil {
			t.Fatalf("hold oauth_narrowed_access_tokens: %v", err)
		}
		form := g.personTrade(t, narrowedBoxSession)
		form.Set("scope", oauthwire.ScopeRead)
		headers := http.Header{"DPoP": {dpopProof(t, box, g.url+"/token")}, oauthwire.HeaderDPoPHolder: {dpopProof(t, newKey(t), g.url+"/token")}}
		traded := make(chan tokenAnswer, 1)
		go func() { traded <- postTokenWith(g.url+"/token", form, headers) }()
		const insert = "insert into oauth_narrowed_access_tokens%"
		waitForBlocked(t, g.pool, holder.Conn().PgConn().PID(), insert)
		trade := blockedPID(t, g.fixture, holder.Conn().PgConn().PID(), insert)
		revoked := make(chan error, 1)
		go func() {
			_, err := g.enrollments().RevokePersonSignIn(ctx, signIn, person, "")
			revoked <- err
		}()
		waitForBlocked(t, g.pool, trade, "%person_signins%")
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release oauth_narrowed_access_tokens: %v", err)
		}
		answer := <-traded
		if answer.err != nil {
			t.Fatalf("the read trade: %v", answer.err)
		}
		token := accessTokenOf(t, answer.status, answer.body)
		if err := <-revoked; err != nil {
			t.Fatalf("the revoke: %v", err)
		}
		if got := g.introspected(t, token); got.Active {
			t.Fatalf("the read token whose trade committed while the revoke waited introspects live: %+v", got)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAProviderNeedsItsSignInRecorder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*identities)
		adjust func(*oauth.ExchangeConfig)
		says   string
	}{
		{name: "no recorder", change: func(*identities) {}, adjust: func(e *oauth.ExchangeConfig) { e.PersonSignIns = nil }, says: "PersonSignIns"},
		{name: "no Google issuer", change: func(id *identities) { id.googleIssuer = issuer{} }, adjust: func(e *oauth.ExchangeConfig) {
			e.MachineCredentials = nil
		}, says: "Google issuer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("building the provider panicked rather than refusing: %v", r)
				}
			}()
			err := buildRefusal(t, c.change, c.adjust)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("oauth.New = %v, want a refusal naming %q", err, c.says)
			}
		})
	}
}

func buildRefusal(t *testing.T, change func(*identities), adjust func(*oauth.ExchangeConfig)) error {
	t.Helper()
	issuerOf := oidctest.New(t)
	issuerOf.PublishKey(t, "google-key")
	keys, err := oidc.NewKeys(context.Background(), issuerOf.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("Google keys: %v", err)
	}
	id := identities{
		googleIssuer:   issuer{URL: issuerOf.URL(), Audience: machineAudience, Keys: keys},
		personAudience: deviceAudience,
		machines:       []google.GoogleEntry{{Account: signInMachine, Service: signInFleet}},
	}
	change(&id)
	registry, err := id.build()
	if err != nil {
		return err
	}
	cfg := oauth.ExchangeConfig{
		Registry:           registry,
		MachineCredentials: func(context.Context, oauth.MachineCredential) (string, error) { return "", nil },
		PersonSignIns:      func(context.Context, oauth.PersonSignIn) (oauth.SignInState, error) { return oauth.SignInState{}, nil },
	}
	adjust(&cfg)
	_, err = oauth.New(oauth.Config{
		DeviceLifetime:  time.Minute,
		AccessLifetime:  time.Minute,
		RefreshLifetime: time.Minute,
		ProofSkew:       time.Second,
		VerificationURL: "https://dispatch.example/credentials/machine",
		Exchange:        cfg,
	}, nil)
	return err
}
