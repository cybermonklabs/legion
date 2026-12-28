package requests

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	// fieldApp is the github-app secret the deployment's BROKER_GITHUB_APP_FIELD_SECRETS named,
	// which the conversion gave an app-field permit, and fieldUnlisted one it never named, which
	// has a credential row of its own and no app-field permit of any principal.
	fieldApp      = "FIELD_APP"
	fieldUnlisted = "UNLISTED_APP"
	// fieldAppID is the App id policytest's github-app value names, which the conversion reads
	// from that value (policytest.TypeValue).
	fieldAppID = "123456"
)

// fieldOwnerPermit and fieldOtherPermit are the Cedar entities of the two people the fixture
// enrolls a session of: the Apps' owner and a person who owns nothing.
var (
	fieldOwnerPermit = `Person::"` + fixtureOperator + `"`
	fieldOtherPermit = `Person::"` + otherPerson + `"`
)

// fieldPermits is an app-field permit of each principal, as the conversion writes one for each
// requester BROKER_GITHUB_APP_FIELD_REQUESTERS named and for the person an owner tag names
// (cedarconvert's addAppField): the principal, the app-field action, the credential as the
// resource, at the automatic kind. Each principal is a Cedar entity, such as Service::"legion".
func fieldPermits(credential string, principals ...string) []policyrev.PolicyRow {
	rows := make([]policyrev.PolicyRow, 0, len(principals))
	for i, principal := range principals {
		rows = append(rows, policyrev.PolicyRow{
			ID: "converted/" + credential + "/app-field/requester/" + strconv.Itoa(i+1), Effect: "permit", Credentials: []string{credential},
			Text: `permit (principal in ` + principal + `, action == Action::"app-field", resource == Credential::"` + credential +
				`") when { context.decision == "automatic" };`,
		})
	}
	return rows
}

// fieldEntity is the Cedar entity the conversion writes for one entry of a requesters list or of
// BROKER_GITHUB_APP_FIELD_REQUESTERS: a person's login as a Person, a service's name as a Service
// (cedarconvert's principalEntity).
func fieldEntity(entry string) string {
	if policy.ValidPersonOwner(entry) {
		return `Person::"` + entry + `"`
	}
	return `Service::"` + entry + `"`
}

// convertedProfile is one profile of a converted credential: its row's name and GitHub scope, and
// the Cedar entities its own requesters list grants it to at once. The use permit written for it
// is the automatic one of those principals, which is what a fixture of the field's answer turns
// on; the conversion's own full condition, over the project facts, the channels and the caps, is
// cedarconvert's to write and its own tests to hold (addUse).
type convertedProfile struct {
	name       string
	github     json.RawMessage
	principals []string
}

// convertedApp is the rows one conversion leaves for credential: its credential row, a row and a
// use permit for each profile, and an app-field permit for each principal of appField, which is
// empty for an App the deployment's BROKER_GITHUB_APP_FIELD_SECRETS never named.
func convertedApp(credential, owner, tier string, appField []string, profiles ...convertedProfile) policyrev.Rows {
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{
		Name: credential, StoreID: policytest.Source(credential),
		Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: owner, Tier: tier,
			Accounts: strings.Fields(policytest.FixtureGitHubOwners), AppID: fieldAppID,
			Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp},
		},
	}}}
	for _, profile := range profiles {
		rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: profile.name, Credential: credential, GitHub: profile.github})
		for i, principal := range profile.principals {
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{
				ID: "converted/" + credential + "/use/" + profile.name + "/" + strconv.Itoa(i+1), Effect: "permit", Credentials: []string{credential},
				Text: `permit (principal in ` + principal + `, action == Action::"use", resource == Profile::"` + profile.name +
					`") when { context.decision == "automatic" };`,
			})
		}
	}
	rows.Policies = append(rows.Policies, fieldPermits(credential, appField...)...)
	return rows
}

// appendRows is every row of each set, in order.
func appendRows(sets ...policyrev.Rows) policyrev.Rows {
	var all policyrev.Rows
	for _, set := range sets {
		all.Credentials = append(all.Credentials, set.Credentials...)
		all.Profiles = append(all.Profiles, set.Profiles...)
		all.Policies = append(all.Policies, set.Policies...)
	}
	return all
}

// convertedScope is a profile row's GitHub block as the conversion writes one, which is the block
// a profiles file leaves for a github-app profile: its accounts, the repositories it is cut to,
// its permissions, and the installations form (policy.ParseProfiles fills the value).
func convertedScope(accounts, repositories []string, permissions map[string]string) json.RawMessage {
	block, err := json.Marshal(policy.GitHubBlock{
		Accounts: accounts, Repositories: repositories, Permissions: permissions, Value: githubname.ValueInstallations,
	})
	if err != nil {
		panic(err)
	}
	return block
}

// fieldProfile is the profile each of this file's credentials is served through, which carries a
// name of its own, as a profiles file serves an App through a profile of another name.
func fieldProfile(credential string) string { return credential + "_READ" }

// fieldRows is the policy store of a deployment that converted both github-app credentials, each
// owned by fixtureOperator and served through one profile, with an app-field permit for every
// principal permits names under that credential and none for a credential it leaves out. Each
// profile's use permit grants both people's own sessions at once, so a caller refused the field
// here is refused it for the app-field permit it has not got and for nothing else: the profile
// it would be served as is granted to it, and a store that adds that one permit answers it.
func fieldRows(permits map[string][]string) policyrev.Rows {
	sets := make([]policyrev.Rows, 0, 2)
	for _, credential := range []string{fieldApp, fieldUnlisted} {
		sets = append(sets, convertedApp(credential, fixtureOperator, policy.TierAgent, permits[credential], convertedProfile{
			name:       fieldProfile(credential),
			github:     convertedScope(strings.Fields(policytest.FixtureGitHubOwners), nil, map[string]string{"metadata": "read"}),
			principals: []string{fieldOwnerPermit, fieldOtherPermit},
		}))
	}
	return appendRows(sets...)
}

// convertedAppKey is the policy store of a fixture that converted APP_KEY: the loader both of its
// replicas bind, and the rows they read, which a test narrows through notListed.
type convertedAppKey struct {
	loader   policy.Loader
	rows     *policyrev.Rows
	tier     string
	appField []string
}

// notListed is the policy change that takes the fixture's session off APP_KEY: its profile's use
// permit names another person, and its app-field permit stays, so the field is answered and no
// profile of it is granted at once. It is what a retag of the stored secret's requesters tag was
// before the conversion; a retag now changes nothing, since the rows carry what the tags said at
// the conversion and a moved credential's tags decide nothing after it (policy's serveFromRows).
func (c convertedAppKey) notListed() func(*testing.T) {
	return func(*testing.T) { *c.rows = appKeyRows(c.tier, c.appField, fieldOtherPermit) }
}

// appKeyRows is the rows one conversion leaves for APP_KEY, the github-app secret targetFixture
// and narrowedFixture serve through a profile of its own name: an app-field permit of each
// principal of appField, and a use permit of each of use.
func appKeyRows(tier string, appField []string, use ...string) policyrev.Rows {
	return convertedApp("APP_KEY", fixtureOperator, tier, appField, convertedProfile{
		name:       "APP_KEY",
		github:     convertedScope(strings.Fields(policytest.FixtureGitHubOwners), nil, map[string]string{"metadata": "read"}),
		principals: use,
	})
}

// appKeyConverted gives m the policy store of a deployment that converted APP_KEY, with an
// app-field permit of each principal (Cedar entities, fieldEntity). It is what targetFixture and
// narrowedFixture set BROKER_GITHUB_APP_FIELD_SECRETS for: the field's answer for that App now
// follows its app-field permits, and its profile is granted to the callers its tags granted it to.
//
// The conversion raises the profile generation, as the load that commits one does, and it answers
// the loader it bound: a second replica of this fixture must load that same loader, or it binds a
// candidate of the generation before against the head the conversion left (policy_fence_test's
// newBehindSceneOf).
func appKeyConverted(t *testing.T, m *Machine, principals ...string) convertedAppKey {
	t.Helper()
	secret, served := m.Policy.Get().Secrets["APP_KEY"]
	if !served || secret.Tier == "" {
		t.Fatalf("the fixture serves APP_KEY as %+v before its conversion; the rows take that profile's tier, and an unserved name would convert at no tier at all", secret)
	}
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy,
		policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))), fixtureService)
	converted := convertedAppKey{rows: &policyrev.Rows{}, tier: secret.Tier, appField: principals}
	*converted.rows = appKeyRows(secret.Tier, principals, fieldOwnerPermit, fieldEntity(fixtureService))
	loader.Policies = countingSource{rows: converted.rows, decided: &atomic.Int64{}}
	converted.loader = loader
	m.Policy = policytest.Bound(t, loader, m.Store, nil)
	return converted
}

// countingSource is the policy source of a deployment whose rows are already converted, counting
// every app-field decision the request machine asks of them: a refusal answered with the count
// still at zero was made before Cedar was asked at all. Its rows are a pointer, so every replica
// that binds one loader reads one policy store, and a change of the rows is the policy change a
// person's propose would leave.
type countingSource struct {
	rows    *policyrev.Rows
	decided *atomic.Int64
}

func (s countingSource) At(context.Context, int64) (policy.CredentialPolicies, error) {
	return s.Of(1, *s.rows)
}

func (s countingSource) Of(revision int64, _ policyrev.Rows) (policy.CredentialPolicies, error) {
	snapshot, err := cedarpolicy.NewSnapshot(revision, *s.rows)
	if err != nil {
		return nil, err
	}
	return countingPolicies{CredentialPolicies: snapshot, decided: s.decided}, nil
}

func (s countingSource) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

type countingPolicies struct {
	policy.CredentialPolicies
	decided *atomic.Int64
}

func (p countingPolicies) Decide(action policy.Action, name string, r policy.Requester, l policy.Lifetime, target policy.Target, judgeAsked bool, groups record.Groups) (policy.Decision, error) {
	if action == policy.ActionAppField {
		p.decided.Add(1)
	}
	return p.CredentialPolicies.Decide(action, name, r, l, target, judgeAsked, groups)
}

// fieldScene is a broker whose policy store holds permits, with a session of the Apps' owner and
// one of another person, and the count of the app-field decisions it has made.
type fieldScene struct {
	m                  *Machine
	owner, other       string
	ownerKey, otherKey *ecdsa.PrivateKey
	decided            *atomic.Int64
}

// newFieldScene is a broker that reads those rows and a profiles file of no profile, at the generation
// after its fixture's: the state a converted deployment is in once its profiles file no longer holds its
// Apps.
func newFieldScene(t *testing.T, permits map[string][]string) *fieldScene {
	t.Helper()
	m, owner, ownerKey, _ := newAppFixture(t)
	for _, credential := range []string{fieldApp, fieldUnlisted} {
		fixtureStore(m).Put(policytest.TypeSecret(credential, fixtureOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	}
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, policytest.ProfilesFile()), fixtureService)
	decided, rows := &atomic.Int64{}, fieldRows(permits)
	loader.Policies = countingSource{rows: &rows, decided: decided}
	m.Policy = policytest.Bound(t, loader, m.Store, nil)
	// This scene is a converted deployment, and says so here: the field is decided by the policy
	// store or by the settings, and a scene that slipped from one to the other would go on passing
	// while it tested the other rule.
	if m.Policy.Get().Unconverted() {
		t.Fatal("the scene's rows leave the store unconverted, so every case of it would be decided by the settings")
	}
	other, otherKey := newEnrollment(t, m.Store, "session", "box-other-"+t.Name(), new(otherPerson), nil)
	return &fieldScene{m: m, owner: owner, other: other, ownerKey: ownerKey, otherKey: otherKey, decided: decided}
}

// ownerAsks and otherAsks are the request each session makes for name with the github_app field a
// client before --target sends, narrowed to one account the App is installed on.
func (s *fieldScene) ownerAsks(t *testing.T, name string) (Request, error) {
	t.Helper()
	return s.asks(t, s.owner, s.ownerKey, name)
}

func (s *fieldScene) otherAsks(t *testing.T, name string) (Request, error) {
	t.Helper()
	return s.asks(t, s.other, s.otherKey, name)
}

func (s *fieldScene) asks(t *testing.T, enrollment string, key *ecdsa.PrivateKey, name string) (Request, error) {
	t.Helper()
	narrowing := GitHubAppNarrowing{Owner: "acme", ReadOnly: true}
	return s.m.CreateNarrowed(t.Context(), fixturePrincipal(t, s.m, enrollment), signRequest(t, s.m, key, "read the repository", name), "", narrowing, "")
}

// TestTheFieldFollowsItsAppFieldPermits is three cases of the field through the request machine:
// the listed App, whose requester list was empty so that the one permit it has is the one its owner
// tag gave, is answered to its owner and to no other person, and the App the deployment never
// listed is answered to nobody, its owner included.
//
// Each case carries in the same test the control that must fail it, and the app-field permit is
// the only difference between a case and its control: every store here grants both people the
// profile the field would serve them at once, so no refusal and no answer rests on the use
// permits. The owner's answer is controlled by a store whose app-field permit of that App is
// gone, under which the owner is answered no field: a build that answered the field without
// reading the permits fails there. Each refusal is controlled by a store that holds the one
// permit the refusal rests on missing, under which the same caller does get the field: a build
// that refused every field fails there.
func TestTheFieldFollowsItsAppFieldPermits(t *testing.T) {
	t.Parallel()
	owned := map[string][]string{fieldApp: {fieldOwnerPermit}}
	scene := newFieldScene(t, owned)
	request, err := scene.ownerAsks(t, fieldApp)
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("the owner's github_app field for %s = %+v, %v; want a grant at once on its app-field permit", fieldApp, request, err)
	}
	if scene.decided.Load() == 0 {
		t.Fatal("that answer asked the policy store for no app-field decision; this test rests on the field being decided there")
	}
	control := newFieldScene(t, nil)
	if refused, err := control.ownerAsks(t, fieldApp); !errors.Is(err, ErrGitHubAppFieldRefused) {
		t.Fatalf("the control, the same deployment with no app-field permit of %s, answers %+v, %v; want ErrGitHubAppFieldRefused, which is the difference this case rests on", fieldApp, refused, err)
	}

	for _, tc := range []struct {
		what    string
		asks    func(*fieldScene, *testing.T, string) (Request, error)
		name    string
		control map[string][]string
		instead string
	}{
		{
			what: "another person asks for an App whose one app-field permit is its owner's",
			asks: (*fieldScene).otherAsks, name: fieldApp,
			control: map[string][]string{fieldApp: {fieldOwnerPermit, fieldOtherPermit}},
			instead: "an app-field permit of that person too",
		},
		{
			what: "the owner asks for an App the deployment never listed",
			asks: (*fieldScene).ownerAsks, name: fieldUnlisted,
			control: map[string][]string{fieldApp: {fieldOwnerPermit}, fieldUnlisted: {fieldOwnerPermit}},
			instead: "an app-field permit of that App's owner",
		},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			refusing := newFieldScene(t, owned)
			request, err := tc.asks(refusing, t, tc.name)
			if !errors.Is(err, ErrGitHubAppFieldRefused) || request.GrantID != nil || request.RecordID != nil {
				t.Fatalf("%s = %+v, %v; want ErrGitHubAppFieldRefused and nothing written", tc.what, request, err)
			}
			if !strings.Contains(err.Error(), "no app-field policy of "+tc.name) {
				t.Errorf("the refusal is %q; want the app-field policy of %s named, so that a refusal for any other reason fails this case", err, tc.name)
			}
			permitting := newFieldScene(t, tc.control)
			permitted, err := tc.asks(permitting, t, tc.name)
			if err != nil || permitted.State != "granted" {
				t.Fatalf("the control, the same deployment with %s, answers %+v, %v; want the field, which is the difference this case rests on", tc.instead, permitted, err)
			}
		})
	}
}

// TestAppFieldOffRefusesBeforeCedar: with BROKER_GITHUB_APP_FIELD off, a caller an app-field permit
// admits is answered no field, by the request route and by the one gate both routes ask
// (checkGitHubAppField), and the policy store is asked for no app-field decision at all, so no
// permit hands the field over while the switch is off.
//
// Its control is the same store, the same gate and the same caller with the switch on, which does
// get the field and does spend an app-field decision: a build whose gate asked Cedar first and
// answered what it allowed fails this test on the switched-off half, and a counter that cannot see
// a decision at all fails it on the control.
func TestAppFieldOffRefusesBeforeCedar(t *testing.T) {
	t.Parallel()
	scene := newFieldScene(t, map[string][]string{fieldApp: {fieldOwnerPermit}})
	requester := policy.Requester{Person: true, Operator: fixtureOperator}
	candidates, err := scene.m.checkGitHubAppField(scene.m.Policy.Get(), fieldApp, "", requester, record.Target{})
	if err != nil || len(candidates) == 0 {
		t.Fatalf("the control, the gate with the switch on, answers %v, %v; want the candidates its permit admits", candidates, err)
	}
	spent := scene.decided.Load()
	if spent == 0 {
		t.Fatal("the control spent no app-field decision; a counter that cannot rise proves nothing about one that stays at zero")
	}
	request, err := scene.ownerAsks(t, fieldApp)
	if err != nil || request.State != "granted" {
		t.Fatalf("the control, the same permit through the request route, answers %+v, %v; want the field", request, err)
	}

	scene.m.GitHubAppFieldOff = true
	spent = scene.decided.Load()
	if candidates, err := scene.m.checkGitHubAppField(scene.m.Policy.Get(), fieldApp, "", requester, record.Target{}); !errors.Is(err, ErrGitHubAppFieldRefused) || candidates != nil {
		t.Fatalf("with the field off the gate answers %v, %v; want ErrGitHubAppFieldRefused and no candidate", candidates, err)
	}
	if got := scene.decided.Load(); got != spent {
		t.Fatalf("with the field off the gate asked the policy store for %d app-field decisions; want none: the refusal stands before Cedar", got-spent)
	}
	refused, err := scene.ownerAsks(t, fieldApp)
	if !errors.Is(err, ErrGitHubAppFieldRefused) || refused.GrantID != nil || refused.RecordID != nil {
		t.Fatalf("with the field off the owner's body = %+v, %v; want ErrGitHubAppFieldRefused and nothing written", refused, err)
	}
	if got := scene.decided.Load(); got != spent {
		t.Fatalf("with the field off the request route asked the policy store for %d app-field decisions; want none", got-spent)
	}
}
