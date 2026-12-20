package policy_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// routedReadOn is the github block of a routed App profile: the installations form, contents at
// read, on acme and beta.
const routedReadOn = `"github": {"accounts": ["acme", "beta"], "permissions": {"contents": "read", "metadata": "read"}}`

// routedApp is a profile entry of name, a profile of the github-app secret APP_KEY behind the
// github kind (policytest.Kinds) with routedReadOn, and then fields, each a JSON member written
// with its leading comma (`, "serves": [...]`).
func routedApp(name, fields string) string {
	return `{"name": "` + name + `", "source": "APP_KEY", "proxy": "github", ` + routedReadOn + fields + `}`
}

// routedToken is a profile entry of name, a profile of the stored token PUBLIC_PAT behind the
// github kind, with no github block: a routed token secret, whose stored value the proxy swaps in
// for every repository it serves. fields are as routedApp takes them.
func routedToken(name, fields string) string {
	return `{"name": "` + name + `", "source": "PUBLIC_PAT", "proxy": "github"` + fields + `}`
}

// TestRoutedProfileRefusesValueTokenOnlyFields: a profile's serves names the repositories the
// airlock proxy chooses it for, so ParseProfiles holds it to the profile it can route: one that is
// no dpop capability, of no github value but the installations form, whose entries are each
// OWNER/* or OWNER/REPO of an account its github block names, and a list that names at least one.
// Each refusal names the profile and the field it refuses. The control rows, a routed App profile
// with a proxy string and one with none, load, the first with its entries case-folded, sorted and
// each once: ParseProfiles reads no source's proxy tag, so whether a routed profile is behind a
// kind is the load's to refuse (TestARoutedProfileBehindNoKindIsRefusedAtTheLoad).
//
// The named reverts: drop any one rule, and its row loads.
func TestRoutedProfileRefusesValueTokenOnlyFields(t *testing.T) {
	t.Parallel()
	t.Run("the control: a routed App profile loads, its entries folded, sorted and each once", func(t *testing.T) {
		profiles, err := policy.ParseProfiles([]byte(profilesFile(
			routedApp("GITHUB_ROUTED", `, "requesters": ["ada@example.com"], "serves": ["beta/*", "ACME/*", "acme/*", "Acme/*"]`))))
		if err != nil {
			t.Fatalf("ParseProfiles of a routed App profile: %v", err)
		}
		if got, want := profiles.Lookup("GITHUB_ROUTED").Serves, []string{"acme/*", "beta/*"}; !slices.Equal(got, want) {
			t.Errorf("GITHUB_ROUTED serves %q; want %q", got, want)
		}
	})
	t.Run("the control: a routed App profile with no proxy string loads", func(t *testing.T) {
		entry := `{"name": "GITHUB_ROUTED", "source": "APP_KEY", ` + routedReadOn + `, "requesters": ["ada@example.com"], "serves": ["acme/*"]}`
		if _, err := policy.ParseProfiles([]byte(profilesFile(entry))); err != nil {
			t.Fatalf("ParseProfiles of a routed App profile with no proxy string: %v", err)
		}
	})
	const requesters = `, "requesters": ["ada@example.com"]`
	for _, row := range []struct {
		name, entry string
		// refused is the start of the refusal, the profile by its index and name and the field.
		refused string
		// words are further words the refusal says.
		words []string
	}{
		{"serves on a proxy block of kind dpop", `{"name": "TEST_MINTED_TOKEN", "serves": ["acme/*"], "proxy": {"hosts": ["dispatch.example.com"], "kind": "dpop"}}`,
			`profiles[0] "TEST_MINTED_TOKEN": serves `, []string{"dpop"}},
		{"serves beside the value token", `{"name": "GITHUB_ROUTED", "source": "APP_KEY", "proxy": "github", "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}` + requesters + `, "serves": ["acme/*"]}`,
			`profiles[0] "GITHUB_ROUTED": serves `, []string{"github.value", "token"}},
		{"serves beside the value app", `{"name": "GITHUB_ROUTED", "source": "APP_KEY", "proxy": "github", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}` + requesters + `, "serves": ["acme/*"]}`,
			`profiles[0] "GITHUB_ROUTED": serves `, []string{"github.value", "app"}},
		{"an entry that names no repository", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme"]`),
			`profiles[0] "GITHUB_ROUTED": serves[0] `, []string{`"acme"`, "OWNER/*", "OWNER/REPO"}},
		{"an entry of three parts", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/*", "acme/proofs/main"]`),
			`profiles[0] "GITHUB_ROUTED": serves[1] `, []string{`"acme/proofs/main"`}},
		{"an entry of every owner", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["*/*"]`),
			`profiles[0] "GITHUB_ROUTED": serves[0] `, []string{`"*/*"`}},
		{"an entry whose name is a pattern", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/proof*"]`),
			`profiles[0] "GITHUB_ROUTED": serves[0] `, []string{`"acme/proof*"`}},
		{"an entry of an owner github.accounts does not name", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/*", "zed/*"]`),
			`profiles[0] "GITHUB_ROUTED": serves[1] `, []string{"zed", "github.accounts"}},
		{"an empty list", routedApp("GITHUB_ROUTED", requesters+`, "serves": []`),
			`profiles[0] "GITHUB_ROUTED": serves `, []string{"empty"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(profilesFile(row.entry)))
			if err == nil {
				t.Fatalf("ParseProfiles of %s loaded; want a refusal starting %q", row.name, row.refused)
			}
			if !strings.Contains(err.Error(), row.refused) {
				t.Fatalf("ParseProfiles of %s = %v; want a refusal starting %q", row.name, err, row.refused)
			}
			for _, word := range row.words {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("ParseProfiles of %s = %v; want it to say %q", row.name, err, word)
				}
			}
		})
	}
}

// TestAnAppProfileServesEachAccountWhole: a routed App profile's installation token of an account
// reaches every repository the installation reaches there, so its serves names each account as
// OWNER/*: an entry of one repository is refused, naming the entry and OWNER/*, and so is OWNER/*
// beside a github.repositories list, which mints tokens of the listed repositories alone, naming
// github.repositories. The controls: every repository of each account beside no list loads, and
// a stored token's serves of one repository, which no installation token backs, loads too. The
// named reverts: policy-app-serves-one-repository and policy-serves-past-repositories.
func TestAnAppProfileServesEachAccountWhole(t *testing.T) {
	t.Parallel()
	listed := func(repositories, serves string) string {
		return `{"name": "GITHUB_ROUTED", "source": "APP_KEY", "proxy": "github", "requesters": ["ada@example.com"], ` +
			`"github": {"accounts": ["acme", "beta"], "repositories": ` + repositories + `, "permissions": {"contents": "read", "metadata": "read"}}, "serves": ` + serves + `}`
	}
	const requesters = `, "requesters": ["ada@example.com"]`
	for _, row := range []struct {
		name, entry string
		// refused is the start of the refusal, "" where the file loads, and says the word it names.
		refused, says string
	}{
		{"one repository of an account", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/proofs"]`), `profiles[0] "GITHUB_ROUTED": serves[0] `, "OWNER/*"},
		{"every repository of one account and one of another", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/*", "beta/b"]`), `profiles[0] "GITHUB_ROUTED": serves[1] `, "OWNER/*"},
		{"every repository of an account beside a list of repositories", listed(`["acme/proofs", "beta/site"]`, `["acme/*"]`), `profiles[0] "GITHUB_ROUTED": serves[0] `, "github.repositories"},
		{"the control: every repository of each account beside no list", routedApp("GITHUB_ROUTED", requesters+`, "serves": ["acme/*", "beta/*"]`), "", ""},
		{"the control: a stored token's one repository", routedToken("GITHUB_PUBLIC", requesters+`, "serves": ["acme/a"]`), "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(profilesFile(row.entry)))
			switch {
			case row.refused == "" && err != nil:
				t.Fatalf("ParseProfiles of %s = %v; want it loaded", row.name, err)
			case row.refused == "":
			case err == nil:
				t.Fatalf("ParseProfiles of %s loaded; want a refusal starting %q", row.name, row.refused)
			case !strings.Contains(err.Error(), row.refused) || !strings.Contains(err.Error(), row.says):
				t.Fatalf("ParseProfiles of %s = %v; want a refusal starting %q naming %s", row.name, err, row.refused, row.says)
			}
		})
	}
}

// TestARoutedProfileNamesItsOwnRequesters: the load refuses a file in which two routed profiles
// one principal may hold serve one repository, which it can check only for principals the file
// names. So a routed profile names its own requesters, and one that leaves them out is refused,
// naming the profile and why, whatever its source's entry says: the requesters a profile with none
// is served to are its source's requesters tag, which is not in the file, and an entry of the
// source's own name is that entry's, not the tag. Every secret states its principals beside the
// repositories it serves.
//
// The named revert: read a routed profile's requesters from its source's entry, and the second
// row loads.
func TestARoutedProfileNamesItsOwnRequesters(t *testing.T) {
	t.Parallel()
	const serves = `, "serves": ["acme/*"]`
	source := `{"name": "APP_KEY", "requesters": ["ada@example.com"], ` + routedReadOn + `}`
	sourceOfNone := `{"name": "APP_KEY", ` + routedReadOn + `}`
	for _, row := range []struct {
		name    string
		entries []string
		loads   bool
	}{
		{"requesters of its own", []string{routedApp("GITHUB_ROUTED", `, "requesters": ["ada@example.com"]`+serves)}, true},
		{"its source's entry's requesters alone", []string{source, routedApp("GITHUB_ROUTED", serves)}, false},
		{"no requesters and no entry of its source", []string{routedApp("GITHUB_ROUTED", serves)}, false},
		{"no requesters and a source's entry of none", []string{sourceOfNone, routedApp("GITHUB_ROUTED", serves)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(profilesFile(row.entries...)))
			if row.loads {
				if err != nil {
					t.Fatalf("ParseProfiles = %v; want the routed profile loaded", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ParseProfiles loaded a routed profile that names no requesters of its own; want it refused")
			}
			for _, word := range []string{`"GITHUB_ROUTED"`, "requesters", "no two secrets serve one repository for one principal"} {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("ParseProfiles = %v; want it to say %q", err, word)
				}
			}
		})
	}
}

// unroutedProfiles is testdata/profiles-unrouted.json: a profiles file of no serves that holds one
// profile of each shape a deployment's file holds (an App's installations and its token, each
// with and without a source, a tier and a maxGrant, GitHub profiles behind a proxy block with
// requesters of their own and without, and non-GitHub profiles behind one), each name made up.
// That a deployment's own file loads is checked where the file is, by `envoy-broker profiles
// check` in that repository's CI.
const unroutedProfiles = "testdata/profiles-unrouted.json"

// TestAFileOfUnroutedProxiedProfilesLoadsUnchanged: the requirement that a routed profile name its
// own requesters holds routed profiles alone, those that declare serves, so a file that declares
// none and holds proxied profiles that leave their requesters to their source (GITHUB_SAMPLE_AGENT,
// SAMPLE_PROBE and SAMPLE_API_KEY) loads. So a broker of this release starts on such a file
// unchanged, and the change that routes a profile (GITHUB_SAMPLE_AGENT gains serves and the
// installations form) gives it requesters of its own in the same edit: routed with none it is
// refused, naming it, and routed with its own it loads.
//
// The named revert: hold every proxied profile to requesters of its own, and the file is refused.
func TestAFileOfUnroutedProxiedProfilesLoadsUnchanged(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(unroutedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := policy.ParseProfiles(data)
	if err != nil {
		t.Fatalf("ParseProfiles of a file of no serves = %v; want it loaded unchanged", err)
	}
	agent := profiles.Lookup("GITHUB_SAMPLE_AGENT")
	if agent == nil || agent.Requesters != nil || agent.Serves != nil {
		t.Fatalf("GITHUB_SAMPLE_AGENT = %+v; want the fixture's profile of no requesters and no serves, which the row is about", agent)
	}
	if _, err := policy.ParseProfiles(routedAgent(t, data, nil)); err == nil || !strings.Contains(err.Error(), `"GITHUB_SAMPLE_AGENT"`) || !strings.Contains(err.Error(), "requesters") {
		t.Fatalf("ParseProfiles of the file with GITHUB_SAMPLE_AGENT routed and no requesters of its own = %v; want it refused naming the profile and its requesters", err)
	}
	if _, err := policy.ParseProfiles(routedAgent(t, data, []string{"person@example.com"})); err != nil {
		t.Fatalf("ParseProfiles of the file with GITHUB_SAMPLE_AGENT routed and given its own requesters = %v; want it loaded", err)
	}
}

// routedAgent is the profiles file data with GITHUB_SAMPLE_AGENT routed: serves sample-org/*, the
// installations form, and requesters where given.
func routedAgent(t *testing.T, data []byte, requesters []string) []byte {
	t.Helper()
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range file["profiles"].([]any) {
		profile := entry.(map[string]any)
		if profile["name"] != "GITHUB_SAMPLE_AGENT" {
			continue
		}
		found = true
		profile["serves"] = []string{"sample-org/*"}
		profile["github"].(map[string]any)["value"] = "installations"
		if requesters != nil {
			profile["requesters"] = requesters
		}
	}
	if !found {
		t.Fatal("the fixture holds no GITHUB_SAMPLE_AGENT to route")
	}
	routed, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return routed
}

// TestARoutedProfileBehindNoKindIsRefusedAtTheLoad: only the airlock proxy chooses a secret by the
// repository a request names, so the policy load, which reads the source's proxy tag, refuses a
// routed profile behind no kind (ReasonProfileSourceNotProxied), saying it is its serves, and
// serves one behind its source's tag with no proxy string of its own, under that tag's kind.
//
// The named revert: hold a routed profile to no kind at the load, and the second row is served.
func TestARoutedProfileBehindNoKindIsRefusedAtTheLoad(t *testing.T) {
	t.Parallel()
	routed := `{"name": "GITHUB_ROUTED", "source": "` + appSourceName + `", "requesters": ["` + appOwner + `"], ` + acmeRead + `, "serves": ["acme/*"]}`
	t.Run("behind its source's proxy tag", func(t *testing.T) {
		cur, _ := profiled(t, []memory.Secret{policytest.Proxied(appSource(), "github")}, routed)
		if got := servedProfile(t, cur.Get(), "GITHUB_ROUTED"); got.Proxy != "github" || !slices.Equal(got.Profile.Serves, []string{"acme/*"}) {
			t.Errorf("GITHUB_ROUTED is served behind %q serving %q; want behind github serving acme/*", got.Proxy, got.Profile.Serves)
		}
	})
	t.Run("behind no kind", func(t *testing.T) {
		cur, _ := profiled(t, []memory.Secret{appSource()}, routed)
		if refusal := refusedProfile(t, cur.Get(), "GITHUB_ROUTED", policy.ReasonProfileSourceNotProxied); !strings.Contains(refusal.Detail, "serves") {
			t.Errorf("GITHUB_ROUTED is refused with %q; want the detail to say its serves needs a kind", refusal.Detail)
		}
	})
}

// TestOverlappingServesWithSharedRequestersRefuseTheFile: the airlock proxy uses the one secret of
// a grant whose serves covers the request's repository, so two routed profiles whose serves
// overlap — OWNER/* overlaps OWNER/* and every OWNER/REPO, OWNER/REPO overlaps itself, compared
// without regard to case — and whose own requesters intersect,
// make ParseProfiles refuse the file, naming both profiles and the entry the two serve alike.
//
// The named reverts: compare entries only where they are the same, and the first row loads.
func TestOverlappingServesWithSharedRequestersRefuseTheFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries []string
		// entry is the repository the refusal names the two as serving alike.
		entry string
	}{
		{"an account's every repository and one of its repositories", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com"], "serves": ["acme/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["ada@example.com"], "serves": ["acme/a"]`),
		}, "acme/a"},
		{"one repository written in two cases", []string{
			routedToken("GITHUB_A", `, "requesters": ["ada@example.com"], "serves": ["Acme/A"]`),
			routedToken("GITHUB_B", `, "requesters": ["ada@example.com"], "serves": ["beta/b", "acme/a"]`),
		}, "acme/a"},
		{"an account's every repository twice", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com"], "serves": ["beta/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["ada@example.com"], "serves": ["acme/x", "beta/*"]`),
		}, "beta/*"},
		{"one requester of several in common", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com", "bob@example.com"], "serves": ["acme/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["bob@example.com", "carol@example.com"], "serves": ["acme/a"]`),
		}, "acme/a"},
		{"one requester of three in common", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com", "bob@example.com", "dan@example.com"], "serves": ["acme/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["dan@example.com"], "serves": ["acme/a"]`),
		}, "acme/a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(profilesFile(row.entries...)))
			if err == nil {
				t.Fatalf("ParseProfiles loaded two routed profiles that serve %s for one requester; want the file refused", row.entry)
			}
			for _, word := range []string{`"GITHUB_A"`, `"GITHUB_B"`, row.entry} {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("ParseProfiles = %v; want it to name %s", err, word)
				}
			}
		})
	}
}

// TestOverlappingServesWithDisjointRequestersLoad: two routed profiles may serve the same
// repositories for principals that do not intersect, as GITHUB_READ and GITHUB_WRITE serve the
// same accounts for different requesters: no grant one principal holds can carry both.
//
// The named revert: refuse an overlap whoever the requesters are, and every row is refused.
func TestOverlappingServesWithDisjointRequestersLoad(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries []string
	}{
		{"an account's every repository and one of its repositories", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com"], "serves": ["acme/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["bob@example.com"], "serves": ["acme/a"]`),
		}},
		{"one repository twice", []string{
			routedToken("GITHUB_A", `, "requesters": ["ada@example.com", "carol@example.com"], "serves": ["acme/a"]`),
			routedToken("GITHUB_B", `, "requesters": ["bob@example.com"], "serves": ["ACME/a"]`),
		}},
		{"several requesters on each side, none in common", []string{
			routedApp("GITHUB_A", `, "requesters": ["ada@example.com", "dan@example.com"], "serves": ["acme/*", "beta/*"]`),
			routedToken("GITHUB_B", `, "requesters": ["bob@example.com", "erin@example.com"], "serves": ["acme/*", "beta/*"]`),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			profiles, err := policy.ParseProfiles([]byte(profilesFile(row.entries...)))
			if err != nil {
				t.Fatalf("ParseProfiles = %v; want two routed profiles of disjoint requesters loaded", err)
			}
			for _, name := range []string{"GITHUB_A", "GITHUB_B"} {
				if profiles.Lookup(name).Serves == nil {
					t.Errorf("%s loaded with no serves", name)
				}
			}
		})
	}
}

// TestServesIsInTheDigestOfARoutedProfileAlone: an unrouted profile's fingerprint is byte for byte
// the one it had before serves existed, the values TestADigestIsTheOneItHadBeforeTheKinds and
// TestAProxyBlocksDigestIsTheOneItHadBeforeTheKinds pin, read here from a file that holds a routed
// profile beside them, in a file of kinds and in a file of proxy blocks; so no grant of an unrouted
// profile ends at the first broker of this release. A routed profile's fingerprint holds its
// serves: a change of them moves it, so the grants made under the old repositories end, and the
// same entries written in another case, order or with one twice move nothing.
//
// The named revert: leave serves out of the fingerprint, and the two routed rows keep one digest.
func TestServesIsInTheDigestOfARoutedProfileAlone(t *testing.T) {
	t.Parallel()
	kinds, err := policy.ParseProfiles([]byte(profilesFile(
		`{"name": "GITHUB_WRITE", "source": "LEGION_IMPLEMENT_APP", "github": {"accounts": ["example-org"], "repositories": ["example-org/legion"], "permissions": {"contents": "write", "metadata": "read"}}}`,
		`{"name": "GOOGLE_READ", "source": "GCS_READER", "requesters": ["ada@example.com"], "maxGrant": "1h", "google": {"scopes": ["devstorage.read_only"]}}`,
		routedApp("GITHUB_ROUTED", `, "requesters": ["ada@example.com"], "serves": ["acme/*"]`),
	)))
	if err != nil {
		t.Fatalf("ParseProfiles of a file of kinds holding a routed profile: %v", err)
	}
	blocks, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(legacyAWS, legacyApp,
		`{"name": "GITHUB_ROUTED", "source": "APP_KEY", "requesters": ["ada@example.com"], `+routedReadOn+`, "serves": ["acme/*"], "proxy": {"hosts": ["api.github.com"], "headers": ["Authorization"]}}`)))
	if err != nil {
		t.Fatalf("ParseProfiles of a file of proxy blocks holding a routed profile: %v", err)
	}
	for _, row := range []struct {
		profiles   policy.Profiles
		name, want string
	}{
		{kinds, "GITHUB_WRITE", "5d1ba4af9bda69953e64e56c42517f3fd8c535012f0d76ac38b301a0063907ed"},
		{kinds, "GOOGLE_READ", "1ae68cb8b561e4892aced4159e44a8efe7a4b04f16f9f201b2559c205549b333"},
		{blocks, "AIRLOCK_AWS_PROBE", "19b2878e60c26ec0ac8ca9340fcf7c6fd94a33fec77f79f3de88af3aba2f4623"},
		{blocks, "GITHUB_READ", "f65349449210f1011d31b6cafc703e6723bb7f0c5a5f81796520291359c7436f"},
	} {
		if got := row.profiles.Digest(row.name); got != row.want {
			t.Errorf("Digest(%s) = %s; want %s, the digest it had before serves", row.name, got, row.want)
		}
	}

	digest := func(t *testing.T, serves string) string {
		t.Helper()
		profiles, err := policy.ParseProfiles([]byte(profilesFile(routedApp("GITHUB_ROUTED", `, "requesters": ["ada@example.com"], "serves": `+serves))))
		if err != nil {
			t.Fatalf("ParseProfiles of GITHUB_ROUTED serving %s: %v", serves, err)
		}
		return profiles.Digest("GITHUB_ROUTED")
	}
	one, both := digest(t, `["acme/*"]`), digest(t, `["acme/*", "beta/*"]`)
	if one == both {
		t.Errorf("GITHUB_ROUTED fingerprints %s serving acme/* and serving acme/* and beta/* too; want the change to move it", one)
	}
	if again := digest(t, `["Beta/*", "acme/*", "ACME/*"]`); again != both {
		t.Errorf("GITHUB_ROUTED fingerprints %s for its entries written in another case and order, and %s as written first; want one", again, both)
	}
	unrouted, err := policy.ParseProfiles([]byte(profilesFile(routedApp("GITHUB_ROUTED", `, "requesters": ["ada@example.com"]`))))
	if err != nil {
		t.Fatalf("ParseProfiles of GITHUB_ROUTED with no serves: %v", err)
	}
	if plain := unrouted.Digest("GITHUB_ROUTED"); plain == one {
		t.Errorf("GITHUB_ROUTED fingerprints %s with serves and without; want serves in it", plain)
	}
}
