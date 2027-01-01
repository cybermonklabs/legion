package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// storedTokens is a github-installations value holding a token of each of accounts, keyed by the
// login as written, "ghs_stored_<account>", which lapses fifty minutes from now (the least a minter
// that runs every ten minutes leaves on a token GitHub gives an hour) and holds permissions.
func storedTokens(t *testing.T, permissions map[string]string, accounts ...string) string {
	t.Helper()
	installations := map[string]any{}
	for i, account := range accounts {
		installations[account] = map[string]any{
			"installation_id": 41 + i, "token": "ghs_stored_" + strings.ToLower(account),
			"expires_at":  time.Now().Add(50 * time.Minute).UTC().Format(time.RFC3339),
			"permissions": permissions, "repository_selection": "all",
		}
	}
	value, err := json.Marshal(map[string]any{"shapeVersion": 1, "installations": installations})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

// readPermissions is what TOKENS_READ asks for: contents and metadata at read.
var readPermissions = map[string]string{"contents": "read", "metadata": "read"}

// tokensRead is the profiles file of TOKENS_READ, a bare token of acme or ada at read, served from
// APP_TOKENS.
var tokensRead = policytest.ProfilesFile(`{"name": "TOKENS_READ", "source": "APP_TOKENS", "github": {"accounts": ["acme", "ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)

// mintedFixture is newAppFixture serving APP_TOKENS, a github-installations secret of tier
// holding value, through the profiles of file, with the broker's own github-installations minter
// and no other: a release that asked GitHub for a token would find no minter to ask.
func mintedFixture(t *testing.T, tier, value, file string) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enrollmentID, key, _ := newAppFixture(t)
	fixtureStore(m).Put(policytest.TypeSecret("APP_TOKENS", fixtureOperator, tier, policy.TypeGitHubInstallations, value))
	m.Policy = policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, file, fixtureService)
	m.Minters = map[string]TypeMinter{policy.TypeGitHubInstallations: {Mint: secrets.GitHubInstallations{}.Mint, Metadata: secrets.GitHubInstallations{}.Metadata}}
	return m, enrollmentID, key
}

// requestRows counts the request rows and credential-request records m holds.
func requestRows(t *testing.T, m *Machine) (rows, records int) {
	t.Helper()
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from credential_requests)`).Scan(&rows, &records); err != nil {
		t.Fatalf("count the request rows: %v", err)
	}
	return rows, records
}

// TestATargetNamingRepositoriesOfAMintedInstallationsProfileIsRefusedWithItsOwnError: a stored
// token was minted for its installation whole before the request, and cannot be cut to
// repositories, so a target naming a repository of a profile served from a github-installations
// secret is refused at Create with ErrTargetRepositoriesRefused, which is an ErrTargetRefused,
// before a request row or a record is written, telling the caller to name the account alone. A
// target naming the account is granted, and its release hands over that account's stored token,
// with no token minted. A value-token profile of two accounts asked for with no target tells the
// caller to name one with --target ACCOUNT, and not with a repository.
//
// The named revert: drop the minted-source rule from gitHubScope, and the repository target is
// granted an installation-wide token the caller did not ask for.
// If this test fails because it is brittle, delete it.
func TestATargetNamingRepositoriesOfAMintedInstallationsProfileIsRefusedWithItsOwnError(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := mintedFixture(t, policy.TierAgent, storedTokens(t, readPermissions, "acme", "ada"), tokensRead)

	_, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_READ", "https://github.com/ada/proofs"), "")
	if !errors.Is(err, ErrTargetRepositoriesRefused) || !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "--target ada") {
		t.Fatalf("Create(TOKENS_READ --target ada/proofs) = %v; want ErrTargetRepositoriesRefused, an ErrTargetRefused, telling the caller --target ada", err)
	}
	if rows, records := requestRows(t, m); rows != 0 || records != 0 {
		t.Fatalf("the refused target left %d request rows and %d records; want none", rows, records)
	}

	_, err = m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_READ"), "")
	if !errors.Is(err, ErrTargetRefused) || errors.Is(err, ErrTargetRepositoriesRefused) || !strings.Contains(err.Error(), "--target ACCOUNT") || strings.Contains(err.Error(), "REPOSITORY") {
		t.Fatalf("Create(TOKENS_READ) with no target = %v; want ErrTargetRefused telling the caller to name one with --target ACCOUNT alone", err)
	}

	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_READ", "https://github.com/ada"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(TOKENS_READ --target ada) = %+v, %v; want a grant", request, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Values["TOKENS_READ"] != "ghs_stored_ada" {
		t.Fatalf("Values = %+v, %v; want ada's stored token", release, err)
	}
}

// cutTokens is a github-installations value holding ada's one token, "ghs_stored_ada", cut by its
// minter to repositories (selected, with its own list), lapsing fifty minutes from now.
func cutTokens(t *testing.T, repositories ...string) string {
	t.Helper()
	value, err := json.Marshal(map[string]any{"shapeVersion": 1, "installations": map[string]any{"ada": map[string]any{
		"installation_id": 42, "token": "ghs_stored_ada",
		"expires_at":  time.Now().Add(50 * time.Minute).UTC().Format(time.RFC3339),
		"permissions": readPermissions, "repository_selection": "selected", "repositories": repositories,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

// repositoryNames is the name of each account/name entry of repositories, the form
// record.Target holds, whose Account carries the account.
func repositoryNames(repositories []string) []string {
	names := make([]string, len(repositories))
	for i, entry := range repositories {
		_, names[i], _ = strings.Cut(entry, "/")
	}
	return names
}

// TestARepositoryTargetOfAMintedInstallationsProfileNamingExactlyItsRepositoriesIsGranted: a
// stored token cut to a profile's repositories needs no cut for a target that names exactly those
// repositories of its account, in any case and order, so such a target is granted and its release
// hands over the stored token with no token minted; this is how a client that always names a
// repository, such as agent-secrets github-session, uses a profile of one repository. A target
// naming fewer of them is refused with ErrTargetRepositoriesRefused, which names the account and
// the repositories to name instead; a target naming one more repository, or another repository,
// is outside the profile and refused ErrTargetRefused; and neither writes a request row. A target
// that names one of the profile's repositories twice, in one spelling or two, names that
// repository and is granted the same scope and the same stored token, since each repository is
// counted once on both sides, as it is wherever else a target is read.
//
// The named revert: refuse every repository target of a minted profile in gitHubScope again, and
// the exact target of either profile is refused.
// If this test fails because it is brittle, delete it.
func TestARepositoryTargetOfAMintedInstallationsProfileNamingExactlyItsRepositoriesIsGranted(t *testing.T) {
	t.Parallel()
	for _, profile := range []struct {
		name         string
		repositories []string
		stored       []string
		exact        []string
	}{
		{"one repository", []string{"ada/proofs"}, nil, []string{"https://github.com/ada/proofs"}},
		{"two repositories", []string{"ada/notes", "ada/proofs"}, nil, []string{"https://github.com/ada/Proofs", "https://github.com/ada/notes"}},
		// A profile may write one repository in two spellings: policy.ParseProfiles lowercases
		// the account and compacts the list as written, so both entries stay. Such a profile
		// takes the same targets as one that writes it once, since the release compares the two
		// lists folded (secrets' repositoriesMismatch) and so does the scope.
		{"two spellings of one repository", []string{"ada/Proofs", "ada/proofs"}, []string{"ada/proofs"}, []string{"https://github.com/ada/proofs"}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			t.Parallel()
			listed, _ := json.Marshal(profile.repositories)
			file := policytest.ProfilesFile(`{"name": "TOKENS_REPO", "source": "APP_TOKENS", "github": {"accounts": ["ada"], "repositories": ` + string(listed) +
				`, "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`)
			stored := profile.stored
			if stored == nil {
				stored = profile.repositories
			}
			m, enrollmentID, key := mintedFixture(t, policy.TierAgent, cutTokens(t, stored...), file)
			create := func(locations ...string) (Request, error) {
				return m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_REPO", locations...), "")
			}

			refusals := []struct {
				name      string
				locations []string
				own       bool
			}{
				{"a superset", append(slices.Clone(profile.exact), "https://github.com/ada/proofs-other"), false},
				{"another repository", []string{"https://github.com/ada/proofs-other"}, false},
			}
			if len(profile.exact) > 1 {
				refusals = append(refusals, struct {
					name      string
					locations []string
					own       bool
				}{"a subset", profile.exact[:1], true})
			}
			for _, row := range refusals {
				_, err := create(row.locations...)
				if !errors.Is(err, ErrTargetRefused) || errors.Is(err, ErrTargetRepositoriesRefused) != row.own {
					t.Errorf("Create(TOKENS_REPO, %s %v) = %v; want ErrTargetRefused, ErrTargetRepositoriesRefused %t", row.name, row.locations, err, row.own)
				}
				if row.own && err != nil && (!strings.Contains(err.Error(), "--target ada") || !strings.Contains(err.Error(), strings.Join(profile.repositories, ", "))) {
					t.Errorf("Create(TOKENS_REPO, %s) = %v; want it to name --target ada and the repositories %v", row.name, err, profile.repositories)
				}
			}
			if rows, records := requestRows(t, m); rows != 0 || records != 0 {
				t.Errorf("the refused targets left %d request rows and %d records; want none", rows, records)
			}

			request, err := create(profile.exact...)
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(TOKENS_REPO, %v) = %+v, %v; want a grant", profile.exact, request, err)
			}
			release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if err != nil || release.Values["TOKENS_REPO"] != "ghs_stored_ada" {
				t.Fatalf("Values = %+v, %v; want ada's stored token", release, err)
			}

			// The account alone takes the same profile, so a profile that writes a repository in
			// two spellings is not one that serves --target ada and refuses --target ada/proofs.
			account, err := create("https://github.com/ada")
			if err != nil || account.GrantID == nil {
				t.Fatalf("Create(TOKENS_REPO, --target ada) = %+v, %v; want a grant", account, err)
			}
			if release, err := m.Values(t.Context(), *account.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values["TOKENS_REPO"] != "ghs_stored_ada" {
				t.Fatalf("Values of --target ada = %+v, %v; want ada's stored token", release, err)
			}

			// Each repeated form names the profile's repositories and nothing else, so each is
			// granted the same scope and released the same stored token. The identical repeat is
			// signed as it is sent: record.AuthorizationDetail.Target compacts a request's
			// locations, as record.TargetLocations compacts a run's --target values before it
			// signs them, so the repeat names its repository once by the time anything decides.
			for _, repeated := range [][]string{
				append(slices.Clone(profile.exact), profile.exact[0]),
				append(slices.Clone(profile.exact), "https://github.com/ada/"+strings.ToUpper(repositoryNames(profile.repositories)[0])),
			} {
				request, err := create(repeated...)
				if err != nil || request.GrantID == nil {
					t.Fatalf("Create(TOKENS_REPO, a repeat %v) = %+v, %v; want the grant the target without it gets", repeated, request, err)
				}
				release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
				if err != nil || release.Values["TOKENS_REPO"] != "ghs_stored_ada" {
					t.Fatalf("Values of the repeat %v = %+v, %v; want ada's stored token", repeated, release, err)
				}
			}

			// The scope keeps the profile's repository list, including its spellings,
			// whether or not the target repeats a repository.
			served := m.Policy.Get().Secrets["TOKENS_REPO"]
			names := repositoryNames(profile.repositories)
			for _, repositories := range [][]string{names, append(slices.Clone(names), names[0])} {
				scope, err := gitHubScope("TOKENS_REPO", served, record.Target{Account: "ada", Repositories: repositories})
				if err != nil || scope == nil || !slices.Equal(scope.Repositories, profile.repositories) {
					t.Errorf("gitHubScope(TOKENS_REPO, %v) = %+v, %v; want the scope of %v", repositories, scope, err, profile.repositories)
				}
			}
		})
	}
}

// TestAMintedInstallationsProfileIsCheckedAgainstItsStoredTokensBeforeAnyoneIsAsked: Create's
// check before an approval reads a profile served from a github-installations secret as its
// release would: a stored token wider than the profile is refused before a request row or a
// record is written, so nobody is asked to approve a release the broker would refuse, while a
// stored token within the profile's permissions leaves the request pending on its approver.
//
// The named revert: keep the check to github-app names, and the wider token's request goes to
// its approver.
// If this test fails because it is brittle, delete it.
func TestAMintedInstallationsProfileIsCheckedAgainstItsStoredTokensBeforeAnyoneIsAsked(t *testing.T) {
	t.Parallel()
	wider := maps.Clone(readPermissions)
	wider["administration"] = "write"
	m, enrollmentID, key := mintedFixture(t, policy.TierHuman, storedTokens(t, wider, "acme", "ada"), tokensRead)
	_, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_READ", "https://github.com/ada"), "")
	if !errors.Is(err, secrets.ErrMintStoredWider) || !strings.Contains(err.Error(), "administration:write") {
		t.Fatalf("Create(TOKENS_READ --target ada) over a token wider than the profile = %v; want ErrMintStoredWider naming administration:write", err)
	}
	if rows, records := requestRows(t, m); rows != 0 || records != 0 {
		t.Fatalf("the refused request left %d request rows and %d records; want none", rows, records)
	}

	fixtureStore(m).Put(policytest.TypeSecret("APP_TOKENS", fixtureOperator, policy.TierHuman, policy.TypeGitHubInstallations, storedTokens(t, readPermissions, "acme", "ada")))
	request, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollmentID), signTargetRequest(t, m, key, "TOKENS_READ", "https://github.com/ada"), "")
	if err != nil || request.State != "pending" {
		t.Fatalf("Create(TOKENS_READ --target ada) over a token within the profile = %+v, %v; want it pending on its approver", request, err)
	}
}

// TestAMintedInstallationsValueSplitsAsAGitHubAppValue: behind the airlock, a release of a
// github-installations profile is taken apart as a github-app profile's is: a bare token is the
// one value slot, and the installations object one slot per account, so the proxy swaps the
// stored token in where the session holds its placeholder, and a command's log is redacted of it.
// If this test fails because it is brittle, delete it.
func TestAMintedInstallationsValueSplitsAsAGitHubAppValue(t *testing.T) {
	t.Parallel()
	split, err := airlockSplitOf("", policy.TypeGitHubInstallations, githubname.ValueToken, "ghs_stored_ada")
	if err != nil || !maps.Equal(split.values, map[string]string{SlotValue: "ghs_stored_ada"}) {
		t.Fatalf("the split of a bare token = %v, %v; want the one value slot holding it", split.values, err)
	}
	installations := `{"installations":{"Ada":{"installation_id":42,"token":"ghs_stored_ada","expires_at":"2026-11-22T13:00:00Z"}}}`
	split, err = airlockSplitOf("", policy.TypeGitHubInstallations, githubname.ValueInstallations, installations)
	if err != nil || !slices.Equal(split.slots(), []string{SlotGitHubPrefix + "ada"}) || split.values[SlotGitHubPrefix+"ada"] != "ghs_stored_ada" {
		t.Fatalf("the split of an installations object = %v, %v; want ada's slot holding its token", split.values, err)
	}
}

// TestAnInstallationsSlotIsTheOneTheProxyReadsForItsOwner: the release writes each installation's
// slot with GitHubSlot, the function the proxy reads the slot of the account a request names with
// during installation binding, so an owner GitHub answered in capitals has the slot a request
// naming it in any case reads. The fold is ASCII's alone: an owner written with U+212A KELVIN SIGN
// keeps it, where strings.ToLower, which the release folded with before, would fold it onto "k"
// and give it the slot of the ASCII login "kelvin-org".
// If this test fails because it is brittle, delete it.
func TestAnInstallationsSlotIsTheOneTheProxyReadsForItsOwner(t *testing.T) {
	t.Parallel()
	const kelvin = "\u212aelvin-org"
	if got := GitHubSlot("Acme-Org"); got != SlotGitHubPrefix+"acme-org" {
		t.Fatalf("GitHubSlot(Acme-Org) = %q; want %q", got, SlotGitHubPrefix+"acme-org")
	}
	if got := GitHubSlot(kelvin); got != SlotGitHubPrefix+kelvin {
		t.Fatalf("GitHubSlot(%q) = %q; want the owner kept, %q: only A-Z is lowered", kelvin, got, SlotGitHubPrefix+kelvin)
	}
	installations := `{"installations":{"Acme-Org":{"installation_id":42,"token":"ghs_acme","expires_at":"2026-11-22T13:00:00Z"},` +
		`"` + kelvin + `":{"installation_id":43,"token":"ghs_kelvin","expires_at":"2026-11-22T13:00:00Z"}}}`
	split, err := airlockSplitOf("", policy.TypeGitHubApp, githubname.ValueInstallations, installations)
	want := map[string]string{GitHubSlot("ACME-ORG"): "ghs_acme", GitHubSlot(kelvin): "ghs_kelvin"}
	if err != nil || !maps.Equal(split.values, want) {
		t.Fatalf("the split of installations Acme-Org and %q = %v, %v; want %v, each slot GitHubSlot's", kelvin, split.values, err, want)
	}
}
