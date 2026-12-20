// packages/envoy/internal/cipher/requests/routed_release_test.go
// The airlock release of a routed App profile (policy.Profile.Serves): each account's slot is the
// scope token of that account alone, the value the proxy holds names each slot's installation and
// the repositories the grant may reach, a target outside what the profile serves is refused, and a
// part nobody else holds is given back on its own.
package requests_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// routedSource is the github-app secret every profile of the routed fixture is a profile of,
// behind the github kind by its proxy tag and installed, at the stand-in, on acme and beta.
const routedSource = "ROUTED_APP"

// The installations of the routed fixture's App, by account.
const (
	routedAcme int64 = 41
	routedBeta int64 = 43
)

// routedRead is the github block of each profile of routedProfiles: contents at read on acme and
// beta, in the value form value.
func routedRead(value string) string {
	return `"github": {"accounts": ["acme", "beta"], "permissions": {"contents": "read", "metadata": "read"}, "value": "` + value + `"}`
}

// routedProfiles are the routed fixture's profiles of ROUTED_APP: GITHUB_ROUTED, the routed App
// profile, which serves every repository of acme and beta to checkOperator; GITHUB_BARE, a
// value-token profile of the same permissions, whose release for one account is the same scope as
// that account's part of GITHUB_ROUTED's; and GITHUB_PLAIN, GITHUB_ROUTED with no serves, an
// installations profile the proxy does not route.
var routedProfiles = policytest.KindsFile(
	`{"name": "GITHUB_ROUTED", "source": "`+routedSource+`", "requesters": ["`+checkOperator+`"], `+routedRead("installations")+`, "serves": ["acme/*", "beta/*"]}`,
	`{"name": "GITHUB_BARE", "source": "`+routedSource+`", `+routedRead("token")+`}`,
	`{"name": "GITHUB_PLAIN", "source": "`+routedSource+`", `+routedRead("installations")+`}`,
)

// someProfiles is GITHUB_SOME alone, a routed App profile of ROUTED_APP on acme, ada and beta that
// serves one repository of acme and every repository of beta, and none of ada.
var someProfiles = policytest.KindsFile(
	`{"name": "GITHUB_SOME", "source": "` + routedSource + `", "requesters": ["` + checkOperator + `"], ` +
		`"github": {"accounts": ["acme", "ada", "beta"], "permissions": {"contents": "read", "metadata": "read"}}, "serves": ["acme/proofs", "beta/*"]}`,
)

// nowhereProfiles is GITHUB_NOWHERE alone, a routed App profile of ROUTED_APP on ada and zed,
// neither of which the stand-in's App is installed on.
var nowhereProfiles = policytest.KindsFile(
	`{"name": "GITHUB_NOWHERE", "source": "` + routedSource + `", "requesters": ["` + checkOperator + `"], ` +
		`"github": {"accounts": ["ada", "zed"], "permissions": {"contents": "read", "metadata": "read"}}, "serves": ["ada/*", "zed/*"]}`,
)

// newRoutedFixture is a broker on a database of its own serving the profiles file of ROUTED_APP,
// its github-app minter and give-back aimed at the stand-in, which is installed on acme
// (routedAcme) and beta (routedBeta) and mints a token of its own for every token request. It is
// a scopeFixture, so its helpers count the mints, the revokes and what GitHub still honours.
func newRoutedFixture(t *testing.T, file string) *scopeFixture {
	t.Helper()
	st := storetest.Open(t)
	app := policytest.Proxied(policytest.TypeSecret(routedSource, checkOperator, policy.TierAgent, policy.TypeGitHubApp, scopeAppValue(t, "123456", "")), "github")
	app.Tags[policy.TagGitHubOwners] = "acme ada beta zed"
	f := &scopeFixture{store: &numberedVersions{Store: memory.New(app), numbers: map[string]map[string]string{}}}
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	f.service = service
	f.stand = proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": routedAcme, "beta": routedBeta}, DistinctTokens: true})
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if isTokenRequest(seen) {
			f.mu.Lock()
			gate := f.gate
			f.mu.Unlock()
			if gate != nil {
				<-gate
			}
		}
		return f.stand.Answer(w, r, seen)
	})
	minter := secrets.GitHubApp{Base: service.URL()}
	f.Machine = &requests.Machine{
		Store:      st,
		Policy:     policytest.ProfiledCurrent(t, f.store, file),
		Secrets:    f.store,
		PendingTTL: 12 * time.Hour,
		Audience:   checkAudience,
		Skew:       time.Minute,
		Replay:     replayer(st),
		Minters:    map[string]requests.Minter{policy.TypeGitHubApp: minter.Mint},
		GiveBacks:  map[string]requests.GiveBack{policy.TypeGitHubApp: minter.GiveBack},
	}
	f.Chain = requests.NewChainVerifier(st, checkAudience, time.Minute, f.Policy)
	return f
}

// routedCreate asks for name as a new session of checkOperator, narrowed to the target locations
// name (none for no target), and answers the grant it is granted at once, that session, and
// Create's refusal, if it refused.
func routedCreate(t *testing.T, f *scopeFixture, name string, locations ...string) (grantID, enrollmentID string, err error) {
	t.Helper()
	enrollmentID, key := ciphertest.InsertSession(t, f.Store.Pool, checkOperator)
	signed, err := record.Sign(key, checkAudience, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations,
	}}, "read a repository", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	request, err := f.Create(t.Context(), enrollmentID, signed, "")
	if err != nil {
		return "", enrollmentID, err
	}
	if request.GrantID == nil {
		t.Fatalf("Create(%s, %q) = %+v; want a grant at once", name, locations, request)
	}
	return *request.GrantID, enrollmentID, nil
}

// routedGrant is routedCreate of a request Create must grant.
func routedGrant(t *testing.T, f *scopeFixture, name string, locations ...string) (grantID, enrollmentID string) {
	t.Helper()
	grantID, enrollmentID, err := routedCreate(t, f, name, locations...)
	if err != nil {
		t.Fatalf("Create(%s, %q): %v", name, locations, err)
	}
	return grantID, enrollmentID
}

// routedValue is what the proxy's release of grantID (AirlockValues) answers for name.
func routedValue(t *testing.T, f *scopeFixture, grantID, name string) requests.AirlockSecret {
	t.Helper()
	values, _, err := f.AirlockValues(t.Context(), grantID)
	if err != nil {
		t.Fatalf("AirlockValues(%s): %v", name, err)
	}
	value, held := values[name]
	if !held {
		t.Fatalf("AirlockValues answered %v; want %s among them", slices.Sorted(maps.Keys(values)), name)
	}
	return value
}

// TestRoutedReleaseHoldsOneScopeTokenPerAccount: the proxy's releases of two grants of a routed
// App profile over acme and beta each answer acme's slot and beta's, and the broker minted two
// tokens for both, one for each account, not one for each account of each release: each account's
// slot is served from the scope token of that account alone. That scope is the one a value-token
// profile of the same source, permissions and repositories releases for that account, so such a
// profile's release is served the same token and mints nothing.
//
// The named revert: mint each account's part directly rather than serve it from the scope tokens,
// and the two releases mint four tokens.
func TestRoutedReleaseHoldsOneScopeTokenPerAccount(t *testing.T) {
	t.Parallel()
	f := newRoutedFixture(t, routedProfiles)
	want := []string{requests.GitHubSlot("acme"), requests.GitHubSlot("beta")}
	var first map[string]string
	for i := range 2 {
		grantID, _ := routedGrant(t, f, "GITHUB_ROUTED")
		slots := routedValue(t, f, grantID, "GITHUB_ROUTED").Slots
		if got := slices.Sorted(maps.Keys(slots)); !slices.Equal(got, want) || slots[want[0]] == "" || slots[want[1]] == "" || slots[want[0]] == slots[want[1]] {
			t.Fatalf("the release of grant %d answered the slots %q; want %q, each its account's own token", i+1, got, want)
		}
		if first == nil {
			first = slots
		} else if !maps.Equal(slots, first) {
			t.Errorf("the second grant's release answered other tokens than the first's; want each account's one scope token")
		}
	}
	if f.mints() != 2 {
		t.Errorf("two releases of two grants over acme and beta minted %d tokens; want two, one for each account", f.mints())
	}
	bare, _ := routedGrant(t, f, "GITHUB_BARE", "https://github.com/beta")
	if token := f.token(t, bare, "GITHUB_BARE"); token != first[requests.GitHubSlot("beta")] || f.mints() != 2 {
		t.Errorf("a value-token release of beta's scope was served another token than beta's slot, or minted (%d mints in all); want beta's one scope token", f.mints())
	}
}

// TestRoutedReleaseNamesEachSlotsInstallation: the value the proxy holds for a GitHub name names,
// by slot, the installation each slot's token is of (AirlockSecret.GitHubScopes): each account's
// slot of a routed profile, of a target's one account where it names one, and of an installations
// profile the proxy does not route, and the value slot of a value-token profile. The proxy names
// the installation a call went out under from it.
//
// The named revert: leave GitHubScopes unfilled, and every row names no installation.
func TestRoutedReleaseNamesEachSlotsInstallation(t *testing.T) {
	t.Parallel()
	f := newRoutedFixture(t, routedProfiles)
	acme := secrets.TokenScope{Account: "acme", InstallationID: routedAcme}
	beta := secrets.TokenScope{Account: "beta", InstallationID: routedBeta}
	for _, row := range []struct {
		name      string
		locations []string
		want      map[string]secrets.TokenScope
	}{
		{"GITHUB_ROUTED", nil, map[string]secrets.TokenScope{requests.GitHubSlot("acme"): acme, requests.GitHubSlot("beta"): beta}},
		{"GITHUB_ROUTED", []string{"https://github.com/beta"}, map[string]secrets.TokenScope{requests.GitHubSlot("beta"): beta}},
		{"GITHUB_PLAIN", nil, map[string]secrets.TokenScope{requests.GitHubSlot("acme"): acme, requests.GitHubSlot("beta"): beta}},
		{"GITHUB_BARE", []string{"https://github.com/acme"}, map[string]secrets.TokenScope{requests.SlotValue: acme}},
	} {
		grantID, _ := routedGrant(t, f, row.name, row.locations...)
		if got := routedValue(t, f, grantID, row.name).GitHubScopes; !maps.Equal(got, row.want) {
			t.Errorf("%s for %q holds the installations %v; want %v", row.name, row.locations, got, row.want)
		}
	}
}

// TestRoutedReleaseServesNarrowedByTheTarget: the value the proxy holds for a routed name names the
// repositories the grant may reach (AirlockSecret.Serves): the profile's serves where the request
// named no target; for an account target, the profile's entries of that account; for a repository
// target, account/repo of each repository of the target the profile serves, lower-cased, sorted and
// each once. A name the proxy does not route names none.
//
// The named revert: copy the profile's serves whatever the target, and the narrowed rows reach
// every repository the profile serves.
func TestRoutedReleaseServesNarrowedByTheTarget(t *testing.T) {
	t.Parallel()
	routed := newRoutedFixture(t, routedProfiles)
	some := newRoutedFixture(t, someProfiles)
	for _, row := range []struct {
		f         *scopeFixture
		name      string
		locations []string
		want      []string
	}{
		{routed, "GITHUB_ROUTED", nil, []string{"acme/*", "beta/*"}},
		{routed, "GITHUB_ROUTED", []string{"https://github.com/acme"}, []string{"acme/*"}},
		{routed, "GITHUB_ROUTED", []string{"https://github.com/acme/a"}, []string{"acme/a"}},
		{routed, "GITHUB_ROUTED", []string{"https://github.com/beta/c", "https://github.com/beta/B"}, []string{"beta/b", "beta/c"}},
		{routed, "GITHUB_PLAIN", nil, nil},
		{some, "GITHUB_SOME", []string{"https://github.com/acme"}, []string{"acme/proofs"}},
		{some, "GITHUB_SOME", []string{"https://github.com/acme/Proofs"}, []string{"acme/proofs"}},
		{some, "GITHUB_SOME", []string{"https://github.com/beta/x"}, []string{"beta/x"}},
	} {
		grantID, _ := routedGrant(t, row.f, row.name, row.locations...)
		if got := routedValue(t, row.f, grantID, row.name).Serves; !slices.Equal(got, row.want) || (got == nil) != (row.want == nil) {
			t.Errorf("%s for %q serves %q; want %q", row.name, row.locations, got, row.want)
		}
	}
}

// TestATargetOutsideARoutedProfilesServesIsRefused: a target narrows a routed profile and never
// reaches past what it serves, so Create refuses a target its serves does not cover
// (ErrTargetRefused), naming the target: a repository of acme other than the one it serves, and
// ada, whose repositories it serves none of though github.accounts names it. The control, the
// repository it serves, is granted.
//
// The named revert: hold a target of a routed profile to its github block alone, and both refused
// rows are granted a grant whose proxy value serves nothing.
func TestATargetOutsideARoutedProfilesServesIsRefused(t *testing.T) {
	t.Parallel()
	f := newRoutedFixture(t, someProfiles)
	routedGrant(t, f, "GITHUB_SOME", "https://github.com/acme/proofs")
	for _, row := range []struct{ location, named string }{
		{"https://github.com/acme/other", "acme/other"},
		{"https://github.com/ada", "ada"},
	} {
		_, _, err := routedCreate(t, f, "GITHUB_SOME", row.location)
		if !errors.Is(err, requests.ErrTargetRefused) || !strings.Contains(err.Error(), row.named) || !strings.Contains(err.Error(), "serves") {
			t.Errorf("Create of GITHUB_SOME for %s = %v; want ErrTargetRefused naming %s and what the profile serves", row.location, err, row.named)
		}
	}
}

// TestARoutedReleaseLeavesOutAnAccountTheAppIsNotInstalledOn: as an installations mint leaves out
// an account the App has no installation on, a routed release has no slot of it: GITHUB_SOME, on
// acme, ada and beta, with the App installed on acme and beta, answers their two slots and mints
// their two tokens. A routed profile on no account the App is installed on is refused as such a
// mint is (secrets.ErrMintNoInstallation), in one line naming each account.
//
// The named revert: join each account's refusal as it is, and the refusal is a line for each.
func TestARoutedReleaseLeavesOutAnAccountTheAppIsNotInstalledOn(t *testing.T) {
	t.Parallel()
	some := newRoutedFixture(t, someProfiles)
	grantID, _ := routedGrant(t, some, "GITHUB_SOME")
	want := []string{requests.GitHubSlot("acme"), requests.GitHubSlot("beta")}
	if got := slices.Sorted(maps.Keys(routedValue(t, some, grantID, "GITHUB_SOME").Slots)); !slices.Equal(got, want) || some.mints() != 2 {
		t.Errorf("the release of GITHUB_SOME answered the slots %q after %d mints; want %q after two", got, some.mints(), want)
	}
	nowhere := newRoutedFixture(t, nowhereProfiles)
	grantID, _ = routedGrant(t, nowhere, "GITHUB_NOWHERE")
	if _, _, err := nowhere.AirlockValues(t.Context(), grantID); !errors.Is(err, secrets.ErrMintNoInstallation) || !strings.Contains(err.Error(), "has no installation on ada, nor on zed") {
		t.Errorf("the release of GITHUB_NOWHERE answered %v; want the App's refusal as having no installation on ada, nor on zed", err)
	}
}

// TestARoutedAccountsTokenReachesOnlyTheRepositoriesItServes: a routed App profile whose serves
// names one repository of an account, and not the account's every one, mints that account's token
// for those repositories alone: GITHUB_SOME, serving acme/proofs and beta/* with no repositories of
// its own, releases an acme token GitHub answers for acme/proofs and refuses for acme/other, and a
// beta token of every beta repository. A call the proxy routes to acme is then held by GitHub's own
// token to what serves routes there. The named revert: requests-routed-part-past-serves, which
// mints each account's token of every repository the installation reaches.
func TestARoutedAccountsTokenReachesOnlyTheRepositoriesItServes(t *testing.T) {
	t.Parallel()
	some := newRoutedFixture(t, someProfiles)
	grantID, _ := routedGrant(t, some, "GITHUB_SOME")
	slots := routedValue(t, some, grantID, "GITHUB_SOME").Slots
	for _, row := range []struct {
		account, repository string
		status              int
	}{
		{"acme", "acme/proofs", http.StatusOK},
		{"acme", "acme/other", http.StatusNotFound},
		{"beta", "beta/anything", http.StatusOK},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, some.service.URL()+"/repos/"+row.repository, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+slots[requests.GitHubSlot(row.account)])
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("read %s with %s's token: %v", row.repository, row.account, err)
		}
		_ = answer.Body.Close()
		if answer.StatusCode != row.status {
			t.Errorf("GitHub answered a read of %s with %s's token %d; want %d", row.repository, row.account, answer.StatusCode, row.status)
		}
	}
}

// TestARoutedPartNobodyHoldsIsGivenBackAlone: a session's release of a routed profile, whose
// placeholders it hands over and whose value it holds back, takes acme's part from the scope
// token a value-token release of acme holds, and mints beta's, which a reread drops while GitHub
// is still answering, so nobody holds it. The release gives back beta's token alone, as the bare
// token it is, and never acme's, which the other grant's calls carry.
//
// The named reverts: give back none of a value any part of which other releases hold, and beta's
// token is left live; give back the whole value, and GitHub revokes acme's.
func TestARoutedPartNobodyHoldsIsGivenBackAlone(t *testing.T) {
	t.Parallel()
	f := newRoutedFixture(t, routedProfiles)
	bare, _ := routedGrant(t, f, "GITHUB_BARE", "https://github.com/acme")
	acme := f.token(t, bare, "GITHUB_BARE")
	grantID, enrollmentID := routedGrant(t, f, "GITHUB_ROUTED")
	gate := f.holdTokens()
	released := make(chan error, 1)
	var release requests.Release
	go func() {
		var err error
		release, err = f.Values(t.Context(), grantID, enrollmentID, requests.ReleaseCall{})
		released <- err
	}()
	testwait.Until(t, "the routed release's token request to reach GitHub", func() (int, bool) {
		minted := f.mints()
		return minted, minted >= 2
	})
	f.DropScopeTokens("GITHUB_ROUTED")
	close(gate)
	if err := <-released; err != nil {
		t.Fatalf("the session's release: %v", err)
	}
	if release.Airlock == nil {
		t.Fatalf("the session's release named nothing behind the proxy: %+v", release)
	}
	want := []string{requests.GitHubSlot("acme"), requests.GitHubSlot("beta")}
	if got := slices.Sorted(maps.Keys(release.Airlock.Names["GITHUB_ROUTED"].Slots)); !slices.Equal(got, want) {
		t.Errorf("the session's release handed placeholders for %q; want %q", got, want)
	}
	f.WaitGiveBacks()
	given := f.revoked()
	if len(given) != 1 || given[0] == acme || f.live(t, given[0]) {
		t.Errorf("the release gave back %d tokens, acme's among them %t; want beta's one token, revoked", len(given), slices.Contains(given, acme))
	}
	if !f.live(t, acme) {
		t.Errorf("GitHub no longer honours acme's scope token, which the value-token grant holds")
	}
}
