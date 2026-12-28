package policy_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestThePolicyStoreStatementIsRead: both readers of a profiles file read its policy_store statement in
// its one form, and refuse every other with the field and the fault named. A file with no statement
// converts nothing, and one that names no App says that the deployment has none, which are two different
// statements. The field in another case, or in a profile, is refused and never left unread: the program
// that deploys the file reads the exact member, so the two must agree on what the file asks for.
//
// Its control is the source mutant policy-field-takes-any-value.
func TestThePolicyStoreStatementIsRead(t *testing.T) {
	t.Parallel()
	const field = "policy_store"
	member := func(name, value string) string { return `{"profiles":[],"` + name + `":` + value + `}` }
	for _, reader := range []struct {
		name string
		read func([]byte) (policy.Profiles, error)
	}{{"parse", policy.ParseProfiles}, {"decode", policy.DecodeProfiles}} {
		for _, row := range []struct {
			name, file string
			converts   bool
			apps       []string
			refusal    []string // what a refusal says, nil for a file that is read
		}{
			{name: "no statement", file: `{"profiles":[]}`},
			{name: "no App", file: member(field, `{"github_apps":[]}`), converts: true},
			{name: "two Apps", file: member(field, `{"github_apps":["ZETA_APP","ALPHA_APP"]}`), converts: true, apps: []string{"ALPHA_APP", "ZETA_APP"}},
			{name: "a dotted name", file: member(field, `{"github_apps":["github.acme"]}`), converts: true, apps: []string{"github.acme"}},

			{name: "true", file: member(field, `true`), refusal: []string{field, "JSON boolean"}},
			{name: "false", file: member(field, `false`), refusal: []string{field, "JSON boolean"}},
			{name: "null", file: member(field, `null`), refusal: []string{field, "JSON null"}},
			{name: "a string", file: member(field, `"true"`), refusal: []string{field, "JSON string"}},
			{name: "a number", file: member(field, `1`), refusal: []string{field, "JSON number"}},
			{name: "a list", file: member(field, `["ALPHA_APP"]`), refusal: []string{field, "JSON array"}},
			{name: "an object of nothing", file: member(field, `{}`), refusal: []string{field, "holds no github_apps"}},
			{name: "another member", file: member(field, `{"github_apps":[],"tokens":[]}`), refusal: []string{field, `unknown field "tokens"`}},
			{name: "the member in another case", file: member(field, `{"GitHub_Apps":[]}`), refusal: []string{field, `unknown field "GitHub_Apps"`}},
			{name: "the member twice", file: member(field, `{"github_apps":[],"github_apps":["ALPHA_APP"]}`), refusal: []string{field, "distinct members"}},
			{name: "a null list", file: member(field, `{"github_apps":null}`), refusal: []string{field, "github_apps", "JSON null"}},
			{name: "a name and no list", file: member(field, `{"github_apps":"ALPHA_APP"}`), refusal: []string{field, "github_apps", "JSON string"}},
			{name: "a number in the list", file: member(field, `{"github_apps":["ALPHA_APP",1]}`), refusal: []string{field, "github_apps[1]", "JSON number"}},
			{name: "a name twice", file: member(field, `{"github_apps":["ALPHA_APP","ALPHA_APP"]}`), refusal: []string{field, "github_apps[1]", "repeats github_apps[0]"}},
			// No two valid names fold onto one: the broker's two foldings (the slug, the kind of a profile's
			// own) keep an uppercase name and a dotted one apart and lose nothing of either. So a list's
			// repeat is reached by a name written twice alone, and a name that would fold onto another, as
			// alpha_app onto ALPHA_APP, is refused for its form before it is compared with any.
			{name: "a name that would fold onto another is refused for its form", file: member(field, `{"github_apps":["ALPHA_APP","alpha_app"]}`),
				refusal: []string{field, "github_apps[1]", "not an agent secret name"}},
			{name: "a name no secret can have", file: member(field, `{"github_apps":["alpha app"]}`), refusal: []string{field, "github_apps[0]"}},
			{name: "the field twice", file: `{"policy_store":{"github_apps":[]},"profiles":[],"policy_store":{"github_apps":["ALPHA_APP"]}}`, refusal: []string{field, "written twice"}},

			{name: "the field in another case", file: member("Policy_Store", `{"github_apps":[]}`), refusal: []string{`"Policy_Store"`, `spelled "policy_store"`}},
			{name: "the field in capitals", file: member("POLICY_STORE", `{"github_apps":["ALPHA_APP"]}`), refusal: []string{`"POLICY_STORE"`, `spelled "policy_store"`}},
			{name: "the field with a letter that folds onto its own", file: member("policy_\u017ftore", `{"github_apps":[]}`), refusal: []string{`spelled "policy_store"`}},
			{name: "the field with a hyphen", file: member("policy-store", `{"github_apps":[]}`), refusal: []string{`unknown field "policy-store"`}},
			{name: "the field in a profile", file: `{"profiles":[{"name":"ALPHA_APP","policy_store":{"github_apps":["ALPHA_APP"]}}]}`, refusal: []string{`unknown field "policy_store"`, "profiles.0"}},
		} {
			t.Run(reader.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				profiles, err := reader.read([]byte(row.file))
				if row.refusal != nil {
					for _, says := range row.refusal {
						if err == nil || !strings.Contains(err.Error(), says) {
							t.Errorf("the file %s = %v; want a refusal that says %s", row.file, err, says)
						}
					}
					return
				}
				if err != nil {
					t.Fatalf("the file %s = %v; want it read", row.file, err)
				}
				if profiles.ConvertsPolicy() != row.converts || !slices.Equal(profiles.ConvertedApps(), row.apps) {
					t.Fatalf("the file %s converts: %t, naming %v; want %t, naming %v", row.file, profiles.ConvertsPolicy(), profiles.ConvertedApps(), row.converts, row.apps)
				}
				if named := profiles.ConvertedApps(); len(named) != 0 {
					named[0] = "OTHER_APP"
					if !slices.Equal(profiles.ConvertedApps(), row.apps) {
						t.Errorf("a caller's change of the names it was given left the file naming %v; want %v still", profiles.ConvertedApps(), row.apps)
					}
				}
			})
		}
	}
}

// TestThePolicyStoreStatementIsInTheFileDigest: files that differ in the statement alone have different
// digests, so a revision committed for one is no revision of the other, and one generation names one
// statement.
func TestThePolicyStoreStatementIsInTheFileDigest(t *testing.T) {
	t.Parallel()
	const file = `{"generation": 1, "profiles": []}`
	digests := map[string]string{}
	for _, text := range []string{file, policytest.PolicyStore(file), policytest.PolicyStore(file, "ALPHA_APP"), policytest.PolicyStore(file, "ALPHA_APP", "ZETA_APP")} {
		digest := policytest.Profiles(t, text).FileDigest()
		if other, held := digests[digest]; held || digest == "" {
			t.Errorf("the files %s and %s have the digest %q; want one of its own for each", other, text, digest)
		}
		digests[digest] = text
	}
}
