package cedarconvert

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TestAProfilesFileOfAnySpellingConverts: the profiles file takes a name in another case and the last
// of a name written twice, and a released file may hold either. Its profile converts to the row that
// the exact spelling converts to, limits included, and a policy row's reader, which takes neither
// spelling, reads that row.
func TestAProfilesFileOfAnySpellingConverts(t *testing.T) {
	const exact = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","proxy":"github",` +
		`"github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read"}},` +
		`"allow":[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]}`
	convert := func(entry string) policyrev.ProfileRow {
		t.Helper()
		profiles, err := policy.ParseProfiles([]byte(policytest.KindsFile(entry)))
		if err != nil {
			t.Fatalf("the profiles file refuses %s: %v", entry, err)
		}
		in := fixture("ada@example.com")
		served := in.Set.Secrets["EXAMPLE_READ"]
		served.Profile, served.Proxy = profiles.Lookup("EXAMPLE_READ"), "github"
		in.Set, in.Profiles = policy.NewSet(map[string]policy.Secret{served.Name: served}), profiles
		rows := converted(t, in)
		if len(rows.Profiles) != 1 {
			t.Fatalf("%s converted to %d profiles; want one", entry, len(rows.Profiles))
		}
		if _, _, err := policy.ProfileServedAs(rows.Profiles[0], policyrev.CredentialAttributes{}, profiles, 0); err != nil {
			t.Errorf("the row that %s converted to is refused: %v", entry, err)
		}
		return rows.Profiles[0]
	}
	want := convert(exact)
	if !strings.Contains(string(want.GitHub), "acme/widgets") || !strings.Contains(string(want.Allow), "/repos/acme/widgets") {
		t.Fatalf("the exact entry converted to the scope %s and the allow %s, which hold no limit to lose", want.GitHub, want.Allow)
	}
	for _, spelling := range [][2]string{
		{`"repositories"`, `"Repositories"`},
		{`"pathPrefix"`, `"pathprefix"`},
		{`"repositories"`, `"repositories":["acme/gadgets"],"repositories"`},
	} {
		entry := strings.Replace(exact, spelling[0], spelling[1], 1)
		got := convert(entry)
		if string(got.GitHub) != string(want.GitHub) || string(got.Allow) != string(want.Allow) {
			t.Errorf("an entry with %s converted to %s and %s; want %s and %s", spelling[1], got.GitHub, got.Allow, want.GitHub, want.Allow)
		}
	}
}

// TestAConversionMovesNoCapability: an entry of the profiles file that names a capability the broker
// mints itself becomes no profile row. That holds where the App being moved is stored under the
// capability's own name, which is what such an entry's source reads as. The App's profile beside it moves
// each time, so a conversion that moved nothing fails too.
func TestAConversionMovesNoCapability(t *testing.T) {
	const capability = "TEST_MINTED_TOKEN"
	for _, app := range []string{testApp, capability} {
		in := fixture("ada@example.com")
		if app != testApp {
			in = renameSource(in, app, policy.TypeGitHubAppKMS, testAppID)
		}
		in.Profiles = policytest.Profiles(t, policytest.KindsFile(
			`{"name": "EXAMPLE_READ", "source": "`+app+`", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`,
			`{"name": "`+capability+`", "proxy": {"kind": "dpop", "hosts": ["dispatch.example.test"], "headers": ["Authorization"]}}`))
		var moved []string
		for _, row := range converted(t, in).Profiles {
			moved = append(moved, row.Name)
		}
		if !slices.Equal(moved, []string{"EXAMPLE_READ"}) {
			t.Errorf("with the App stored as %s, the conversion wrote the profiles %v; want EXAMPLE_READ alone", app, moved)
		}
	}
}
