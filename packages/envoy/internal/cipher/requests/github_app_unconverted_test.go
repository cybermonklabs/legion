package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// unconvertedFieldGate asks the one gate both routes ask, on the set the machine serves now.
func unconvertedFieldGate(t *testing.T, m *Machine, name string, requester policy.Requester) ([]string, error) {
	t.Helper()
	set := m.Policy.Get()
	if !set.Unconverted() {
		t.Fatal("the fixture's store has converted, so this case says nothing about an unconverted one")
	}
	return m.checkGitHubAppField(set, name, "", requester, record.Target{})
}

// TestUnconvertedStoreAnswersTheFieldBySettings holds the field to the rules of the release before
// this one while the served store has converted nothing: a deployment activates a policy only once
// every serving process holds the candidate, so a process that refused every field until the
// conversion would take the field away from a running fleet.
//
// On the unconverted store the settings alone decide, so a caller the requester list names is
// served and one it does not is refused. The planted fault requests-field-ignores-the-conversion,
// which asks the policy store on an unconverted set, refuses the named caller, and this test must
// fail on it.
func TestUnconvertedStoreAnswersTheFieldBySettings(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newAppFixture(t, fieldApp)
	m.GitHubAppFieldSecrets = []string{fieldApp}
	m.GitHubAppFieldRequesters = []string{fixtureOperator}
	named := policy.Requester{Person: true, Operator: fixtureOperator}
	stranger := policy.Requester{Person: true, Operator: otherPerson}

	candidates, err := unconvertedFieldGate(t, m, fieldApp, named)
	if err != nil || len(candidates) == 0 {
		t.Fatalf("an unconverted store answers the named requester %v, %v; want the profiles the settings serve", candidates, err)
	}
	if got, err := unconvertedFieldGate(t, m, fieldApp, stranger); !errors.Is(err, ErrGitHubAppFieldRefused) || got != nil {
		t.Fatalf("an unconverted store answers a requester no setting names %v, %v; want the refusal", got, err)
	}
	m.GitHubAppFieldSecrets = nil
	if got, err := unconvertedFieldGate(t, m, fieldApp, named); !errors.Is(err, ErrGitHubAppFieldRefused) || got != nil {
		t.Fatalf("an unconverted store answers an App BROKER_GITHUB_APP_FIELD_SECRETS does not name %v, %v; want the refusal", got, err)
	}
}

// TestConvertedStoreIgnoresTheSettings holds the two rules apart in both directions on a store
// that has converted: a caller the settings would serve and no permit admits is refused, and a
// caller the settings would refuse and a permit admits is served. The planted fault
// requests-field-answers-after-the-conversion, which lets the settings answer a converted store,
// is what this test must fail on.
func TestConvertedStoreIgnoresTheSettings(t *testing.T) {
	t.Parallel()
	scene := newFieldScene(t, map[string][]string{fieldApp: {fieldOtherPermit}})
	set := scene.m.Policy.Get()
	if set.Unconverted() {
		t.Fatal("the scene's store has converted nothing, so this test says nothing about a converted one")
	}
	scene.m.GitHubAppFieldSecrets = []string{fieldApp}
	scene.m.GitHubAppFieldRequesters = []string{fixtureOperator}

	owner := policy.Requester{Person: true, Operator: fixtureOperator}
	if got, err := scene.m.checkGitHubAppField(set, fieldApp, "", owner, record.Target{}); !errors.Is(err, ErrGitHubAppFieldRefused) || got != nil {
		t.Fatalf("a converted store serves the caller the old settings name %v, %v; want the permits alone to decide", got, err)
	}
	other := policy.Requester{Person: true, Operator: otherPerson}
	if got, err := scene.m.checkGitHubAppField(set, fieldApp, "", other, record.Target{}); err != nil || len(got) == 0 {
		t.Fatalf("a converted store refuses the caller its permit admits %v, %v; want the permit's answer", got, err)
	}
}

// unconvertedNarrowedProfile is TASK_APP's one profile, whose allow narrows it at the proxy;
// unconvertedPlainProfile is the same App served without that narrowing. Both sit behind the
// github kind, so a secret of theirs carries a Proxy and policy.ReasonProjectChannelsNeedAirlock
// cannot answer ahead of the field's own rule, since that one wants Proxy == ""
// (policy/evaluate.go:296). The narrowing cannot be told by the tag alone: a profile with an allow
// is served only from a source carrying proxy-narrowed (policy.ReasonProfileAllowNotNarrowed), and
// such a source is served through that one profile alone (policy.ReasonProxyNarrowedProfiles), so
// the plain profile drops the tag and the allow together and changes nothing else.
const (
	unconvertedNarrowedProfile = `{"name": "GITHUB_NARROWED", "source": "TASK_APP", "requesters": ["` + fixtureService + `"], "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github", "allow": [{"method": "GET", "pathPrefix": "/repos/acme/"}]}`
	unconvertedPlainProfile    = `{"name": "GITHUB_PLAIN", "source": "TASK_APP", "requesters": ["` + fixtureService + `"], "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github"}`
)

// The three states TASK_APP is served in below: plainly behind the github kind, narrowed at the
// proxy, and carrying project-channels=slack.
const (
	unconvertedPlain    = "plain"
	unconvertedNarrowed = "narrowed"
	unconvertedChannels = "channels"
)

// unconvertedFieldFixture is a deployment that has converted nothing and serves TASK_APP through
// one profile behind the github kind, in one of those states, with the settings naming that App
// and that caller. The roll replaces the fixture's rows with a profiles file alone, which is what
// makes the set unconverted, and the fixture asserts the state it was asked for rather than
// trusting it.
func unconvertedFieldFixture(t *testing.T, state string) *taskFixture {
	t.Helper()
	f := newFieldFixture(t, fixtureService)
	local := fixtureStore(f.m)
	app, ok := local.Get(policytest.ID("TASK_APP"))
	if !ok {
		t.Fatalf("the store holds no %s", policytest.ID("TASK_APP"))
	}
	profile, file := "GITHUB_PLAIN", policytest.KindsFile(unconvertedPlainProfile)
	switch state {
	case unconvertedNarrowed:
		app.Tags = maps.Clone(app.Tags)
		local.Put(policytest.Narrowed(app))
		profile, file = "GITHUB_NARROWED", policytest.KindsFile(unconvertedNarrowedProfile)
	case unconvertedChannels:
		app.Tags = maps.Clone(app.Tags)
		app.Tags[policy.TagProjectChannels] = policy.ProjectChannelsSlack
		local.Put(app)
	}
	loader := policytest.Loader(local, fixtureService)
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, f.m.Policy, file), fixtureService)
	loader.Configuration.GitHubAppFieldSecrets, loader.Configuration.GitHubAppFieldRequesters = []string{"TASK_APP"}, []string{fixtureService}
	rebind(t, f.m, loader)
	set := f.m.Policy.Get()
	if !set.Unconverted() {
		t.Fatal("the rolled deployment has converted, so this case says nothing about the rules a store without rows is served by")
	}
	served := set.Secrets[profile]
	if served.Profile == nil || served.Profile.GitHub == nil || served.Proxy == "" ||
		served.ProxyNarrowed != (state == unconvertedNarrowed) || (served.ProjectChannels != "") != (state == unconvertedChannels) {
		t.Fatalf("the policy serves %s as %+v (refused: %+v); want a GitHub profile behind a kind, in the state %q", profile, served, set.Refused, state)
	}
	return f
}

// TestAnUnconvertedStoreHandsOverNoProxyNarrowedApp: while the store has converted nothing, an App
// the proxy holds to its limits is never handed over through the github_app field, though
// BROKER_GITHUB_APP_FIELD_SECRETS names it and the field serves the requester, since the field's
// token goes past the proxy. Two states are held: one tagged proxy-narrowed, whose one profile's
// allow the proxy alone enforces, and one tagged project-channels=slack, whose use a private
// project's owner limits to the places they named, which again only the proxy can hold it to.
// Each request is refused with nothing written.
//
// Its control is the last case: the same App, the same caller and the same settings carrying
// neither tag is served, so each refusal rests on the tag it names and on nothing else. The
// planted faults requests-field-serves-proxy-narrowed and requests-field-serves-project-channels
// serve one state each, and this test must fail on both. The project-channels App is served behind
// the github kind, so policy.ReasonProjectChannelsNeedAirlock cannot refuse it first: that one
// wants Proxy == "" (policy/evaluate.go:296), and a case it answered would pass under the fault.
func TestAnUnconvertedStoreHandsOverNoProxyNarrowedApp(t *testing.T) {
	t.Parallel()
	const refusal = "TASK_APP is no github-app profile the field may narrow"
	t.Run("narrowed at the proxy", func(t *testing.T) {
		t.Parallel()
		f := unconvertedFieldFixture(t, unconvertedNarrowed)
		request, _, err := f.askField(t, "widgets")
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) = %+v, %v; want ErrGitHubAppFieldRefused saying %q", request, err, refusal)
		}
		f.requireNothingWritten(t, "the refused request")
	})
	t.Run("held to a private project's channels", func(t *testing.T) {
		t.Parallel()
		f := unconvertedFieldFixture(t, unconvertedChannels)
		request, _, err := f.askField(t, "widgets")
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("CreateNarrowed(TASK_APP, acme/widgets) on a project-channels App = %+v, %v; want ErrGitHubAppFieldRefused saying %q", request, err, refusal)
		}
		f.requireNothingWritten(t, "the refused request")
	})
	t.Run("the control, the same App with no narrowing", func(t *testing.T) {
		t.Parallel()
		f := unconvertedFieldFixture(t, unconvertedPlain)
		request, _, err := f.askField(t, "widgets")
		if err != nil || request.State != "granted" {
			t.Fatalf("the control, TASK_APP served through a profile the proxy does not hold, answers %+v, %v; want the field, which is the difference this case rests on", request, err)
		}
	})
}

// TestAnUnconvertedStoreRefusesAReleasesProfileInMainsOrder is the gate a narrowed release asks on
// a store that has converted nothing, of its grant's profile where that profile is no longer one
// the field may narrow while another profile of its App still is. The release before this one ran
// the whole gate over the App first, the requester included, and only then held the grant's
// profile to its candidates, naming the profile: so a requester the settings do not serve is
// refused for that, and one they serve is refused naming the profile and not its App. The control
// is the same gate asked of the App's servable profile, which answers it alone.
func TestAnUnconvertedStoreRefusesAReleasesProfileInMainsOrder(t *testing.T) {
	t.Parallel()
	f := unconvertedFieldFixture(t, unconvertedPlain)
	set := f.m.Policy.Get()
	if !set.Unconverted() {
		t.Fatal("the fixture's store has converted, so this case says nothing about an unconverted one")
	}
	field := gitHubAppFieldUnder(set)
	served := policy.Requester{Service: fixtureService}
	stranger := policy.Requester{Person: true, Operator: otherPerson}
	const gone = "GITHUB_GONE"
	for _, row := range []struct {
		what      string
		requester policy.Requester
		says      string
	}{
		{"a requester the settings do not serve", stranger, "this requester is served no github_app field: BROKER_GITHUB_APP_FIELD_REQUESTERS does not name it and it does not own TASK_APP"},
		{"a requester the settings serve", served, gone + " is no github-app profile the field may narrow"},
	} {
		got, err := field.checkGitHubAppField(set, "TASK_APP", gone, row.requester, record.Target{})
		if want := ErrGitHubAppFieldRefused.Error() + " (" + row.says + ")"; err == nil || err.Error() != want || got != nil {
			t.Errorf("the release of %s's grant for %s = %v, %v; want %q", gone, row.what, got, err, want)
		}
	}
	if got, err := field.checkGitHubAppField(set, "TASK_APP", "GITHUB_PLAIN", served, record.Target{}); err != nil || len(got) != 1 || got[0] != "GITHUB_PLAIN" {
		t.Fatalf("the control, the release of GITHUB_PLAIN's grant for a requester the settings serve = %v, %v; want GITHUB_PLAIN alone", got, err)
	}
}

// The five credentials of the converted scene below. Each is served through one profile behind the
// github kind, and they differ in the tag, the allow or the project-channels value alone: the field
// must refuse the first four and serve the last, so each refusal rests on one term of
// gitHubAppServable and on nothing else. channelsFieldApp carries project-channels=slack and is
// behind the github kind, so policy.ReasonProjectChannelsNeedAirlock, which wants Proxy == ""
// (policy/evaluate.go:296), cannot refuse it first; the field's own term is what answers it.
// taggedFieldApp carries the proxy-narrowed tag with no allow of its own, which the profiles
// file could not express (policy.ReasonProxyNarrowedProfiles wants the allow beside the tag) and
// the policy store can: neither the converted serve path (ProfileServedAs, which reads the tag at
// profileset.go:1614 and the row's allow apart from it) nor policywrite applies the narrowed rule
// to rows, so an owner may take the allow off such a profile and leave the tag. It is the one
// credential the narrowing term alone refuses, and the fault
// requests-field-serves-a-narrowed-app-with-no-allow is what this case must fail on.
const (
	narrowedFieldApp = "NARROWED_FIELD_APP"
	taggedFieldApp   = "TAGGED_FIELD_APP"
	allowFieldApp    = "ALLOW_FIELD_APP"
	channelsFieldApp = "CHANNELS_FIELD_APP"
	plainFieldApp    = "PLAIN_FIELD_APP"
)

// convertedProxyRows is one converted credential served through one profile behind the github
// kind, with an app-field permit of its owner and a use permit of the same person, so a caller
// refused the field here is refused it for what the profile carries and for nothing else: the
// profile it would be served as is granted to it at once.
func convertedProxyRows(credential string, narrowed bool, allow json.RawMessage, channels string) policyrev.Rows {
	legacy := map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagProxy: "github"}
	if narrowed {
		legacy[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
	}
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{
		Name: credential, StoreID: policytest.Source(credential),
		Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: fixtureOperator, Tier: policy.TierAgent, ProjectChannels: channels,
			Accounts: strings.Fields(policytest.FixtureGitHubOwners), AppID: fieldAppID, Legacy: legacy,
		},
	}}}
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{
		Name: fieldProfile(credential), Credential: credential, ProxyKind: "github", Allow: allow,
		GitHub: convertedScope(strings.Fields(policytest.FixtureGitHubOwners), nil, map[string]string{"metadata": "read"}),
	})
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{
		ID: "converted/" + credential + "/use/1", Effect: "permit", Credentials: []string{credential},
		Text: `permit (principal in ` + fieldOwnerPermit + `, action == Action::"use", resource == Profile::"` +
			fieldProfile(credential) + `") when { context.decision == "automatic" };`,
	})
	return appendRows(rows, policyrev.Rows{Policies: fieldPermits(credential, fieldOwnerPermit)})
}

// convertedProxyScene is a deployment that has converted the five credentials above and reads the
// kinds of its file and no profile. It states that it is on the converted side and fails if the set
// says otherwise.
func convertedProxyScene(t *testing.T) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, owner, ownerKey, _ := newAppFixture(t)
	allow := json.RawMessage(`[{"method": "GET", "pathPrefix": "/repos/acme/"}]`)
	var rows policyrev.Rows
	for _, c := range []struct {
		credential string
		narrowed   bool
		allow      json.RawMessage
		channels   string
	}{
		{narrowedFieldApp, true, allow, ""}, {taggedFieldApp, true, nil, ""},
		{allowFieldApp, false, allow, ""}, {channelsFieldApp, false, nil, policy.ProjectChannelsSlack},
		{plainFieldApp, false, nil, ""},
	} {
		fixtureStore(m).Put(policytest.TypeSecret(c.credential, fixtureOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		rows = appendRows(rows, convertedProxyRows(c.credential, c.narrowed, c.allow, c.channels))
	}
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	// The kinds alone and no profile, at a raise: each profile row names the github kind, which the
	// deployment's file still declares after the conversion took its profiles.
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, policytest.KindsFile()), fixtureService)
	loader.Policies = countingSource{rows: &rows, decided: &atomic.Int64{}}
	// The settings are set and name every one of them, so nothing below can be read as a refusal
	// the settings made: on a converted store they answer nothing at all.
	loader.Configuration.GitHubAppFieldSecrets = []string{narrowedFieldApp, taggedFieldApp, allowFieldApp, channelsFieldApp, plainFieldApp}
	loader.Configuration.GitHubAppFieldRequesters = []string{fixtureOperator}
	m.Policy = policytest.Bound(t, loader, m.Store, nil)
	if m.Policy.Get().Unconverted() {
		t.Fatal("the scene's rows leave the store unconverted, so every case of it would be decided by the settings")
	}
	return m, owner, ownerKey
}

// convertedFieldGrant writes the grant a broker that served such an App through the field would
// have made, so the release can be asked for one.
func convertedFieldGrant(t *testing.T, m *Machine, enrollment, name string, narrowing GitHubAppNarrowing) string {
	t.Helper()
	set := m.Policy.Get()
	served := set.Secrets[name]
	target := narrowing.target()
	var grantID string
	if err := m.Store.Pool.QueryRow(t.Context(), `with request as (
			insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, decided_at)
			values (gen_random_uuid(), $1::uuid, 'read the repository', 'granted', $2, 3600, now()) returning id
		), secret as (
			insert into request_secrets (request_id, name, decision, source, airlock_digest, airlock_kind, target_account, target_repositories, github_app_field, github_app_read_only)
			select id, $3, $4, $5, $6, $7::jsonb, $8, $9, true, $10 from request
		)
		insert into grants (id, request_id, enrollment_id, expires_at)
		select gen_random_uuid(), id, $1::uuid, now() + interval '1 hour' from request
		returning id`,
		enrollment, set.Version, name, policy.Automatic, served.Source, served.ProfileDigest, reachOf(set, name).column(),
		target.Account, target.Repositories, narrowing.ReadOnly).Scan(&grantID); err != nil {
		t.Fatalf("write the field's grant of %s: %v", name, err)
	}
	return grantID
}

// TestAConvertedStoreHandsOverNoProxyNarrowedApp: after the conversion, an App the proxy holds to
// its limits is never handed over through the github_app field, though an app-field permit names
// the caller and BROKER_GITHUB_APP_FIELD_SECRETS names the App. Four credentials are refused for
// four reasons that must each stand on its own: the proxy-narrowed tag with an allow, the tag
// alone, an allow an owner wrote on a profile of a credential no tag marks, which is the one the
// conversion makes possible and the tag says nothing about, and project-channels=slack, which
// holds a private project's credential to the places its owner named and which only the proxy can
// hold it to.
//
// The control is the fifth credential, alike in every other way and carrying none of these, which
// is served to the same caller: so each refusal rests on the value it names and on nothing else.
// Four planted faults each serve a different one of the first four, and this test must fail on
// each: requests-field-serves-proxy-narrowed drops both narrowing terms and serves the narrowed
// App, requests-field-serves-a-narrowed-app-with-no-allow drops the tag's term and serves the
// tagged credential with no allow, requests-field-serves-a-profile-with-an-allow drops the allow's
// term and serves the owner-written allow, and requests-field-serves-project-channels drops the
// project-channels term and serves that credential. No one term hides another's fault here, since
// each credential carries exactly one of the values that refuse it, except the first, which the
// first fault breaks both of.
func TestAConvertedStoreHandsOverNoProxyNarrowedApp(t *testing.T) {
	t.Parallel()
	m, owner, ownerKey := convertedProxyScene(t)
	set := m.Policy.Get()
	for _, name := range []string{narrowedFieldApp, taggedFieldApp, allowFieldApp, channelsFieldApp, plainFieldApp} {
		served := set.Secrets[fieldProfile(name)]
		if served.Profile == nil || served.Profile.GitHub == nil || served.Proxy == "" || (served.ProjectChannels != "") != (name == channelsFieldApp) {
			t.Fatalf("the policy serves %s as %+v (refused: %+v); want a GitHub profile behind a kind carrying project-channels only for %s, or a refusal below says nothing about the field", fieldProfile(name), served, set.Refused, channelsFieldApp)
		}
	}

	narrowing := GitHubAppNarrowing{Owner: "acme", ReadOnly: true}
	ask := func(t *testing.T, name string) (Request, error) {
		t.Helper()
		return m.CreateNarrowed(t.Context(), fixturePrincipal(t, m, owner), signRequest(t, m, ownerKey, "read the repository", name), "", narrowing, "")
	}
	for _, name := range []string{narrowedFieldApp, taggedFieldApp, allowFieldApp, channelsFieldApp} {
		request, err := ask(t, name)
		if !errors.Is(err, ErrGitHubAppFieldRefused) || !strings.Contains(err.Error(), name+" is no github-app profile the field may narrow") {
			t.Fatalf("CreateNarrowed(%s) = %+v, %v; want ErrGitHubAppFieldRefused naming it", name, request, err)
		}
		grantID := convertedFieldGrant(t, m, owner, fieldProfile(name), narrowing)
		release, err := m.ValuesNarrowed(t.Context(), grantID, owner, ReleaseCall{}, narrowing)
		if !errors.Is(err, ErrGitHubAppFieldRefused) || release.Values[name] != "" {
			t.Fatalf("ValuesNarrowed(%s) answered a token: %t, and %v; want ErrGitHubAppFieldRefused", fieldProfile(name), release.Values[name] != "", err)
		}
	}
	if request, err := ask(t, plainFieldApp); err != nil || request.State != "granted" {
		t.Fatalf("the control, the same App carrying none of those values, answers %+v, %v; want the field, which is the difference each case above rests on", request, err)
	}
}
