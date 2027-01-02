package policy_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// The profiles of a file written before the kinds, one proxy block of each kind a block took then
// and one of a GitHub App's profile, each a profile of the name its tests serve.
const (
	// legacyPAT is a stored token's profile of its own name, behind a block of no kind.
	legacyPAT = `{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com", "uploads.github.com"], "headers": ["Authorization"]}}`
	// legacyRows is a stored token's profile of its own name, behind a block of no kind with an
	// allow and no headers, which is the default header.
	legacyRows = `{"name": "ADMIN_ROWS", "proxy": {"hosts": ["api.example.com"], "allow": [{"method": "GET", "pathPrefix": "/v1/"}]}}`
	// legacyAWS is a stored AWS key pair's profile of its own name, behind a block of kind aws.
	legacyAWS = `{"name": "AIRLOCK_AWS_PROBE", "proxy": {"hosts": ["sts.amazonaws.com"], "kind": "aws"}}`
	// legacyAzure is an azure-login secret's profile of its own name, behind a block of kind azure.
	legacyAzure = `{"name": "AZURE_ADMIN", "proxy": {"hosts": ["login.microsoftonline.com", "management.azure.com"], "headers": ["Authorization"], "kind": "azure"}}`
	// legacyApp is a GitHub App's bare-token profile, behind a block of no kind.
	legacyApp = `{"name": "GITHUB_READ", "source": "LEGION_IMPLEMENT_APP",
  "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"},
  "proxy": {"hosts": ["api.github.com"], "headers": ["Authorization"]}}`
)

// legacySources is the store behind the legacy profiles: each profile's source, none with a proxy
// tag, as no secret carried one before the kinds, and UNPROXIED_TOKEN, a stored token no profile
// names.
func legacySources() []memory.Secret {
	return []memory.Secret{
		policytest.Secret("GITHUB_ADMIN_PAT", appOwner, policy.TierAgent, "pat-v1"),
		policytest.Secret("ADMIN_ROWS", appOwner, policy.TierAgent, "rows-v1"),
		policytest.Secret("AIRLOCK_AWS_PROBE", appOwner, policy.TierAgent, "aws-pair-v1"),
		policytest.TypeSecret("AZURE_ADMIN", appOwner, policy.TierAgent, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)),
		appSource(),
		policytest.Secret("UNPROXIED_TOKEN", appOwner, policy.TierAgent, "plain-v1"),
	}
}

// TestAFileOfNoKindsServesItsProxyBlocksAsBefore: a profiles file that declares no kinds, as every
// deployment's file did before the kinds, loads, and each proxy block of kind "", aws or azure is
// served as the broker before the kinds served it: its name is behind the proxy, bound to the
// block's hosts, headers and allow and nothing else, in the way its source's type takes (a stored
// value swaps, a GitHub App's token is minted and swapped, a stored key pair under aws signs, an
// azure-login exchanges), and a request is decided by the block's allow. The file still declares
// no kind (Kinds), so no proxy tag names the kind a block is served behind: a secret tagged with
// one is refused as naming no kind of the file, as under a file of no blocks. A stored token no
// block names is behind nothing.
// If this test fails because it is brittle, delete it.
func TestAFileOfNoKindsServesItsProxyBlocksAsBefore(t *testing.T) {
	file := policytest.ProfilesFile(legacyPAT, legacyRows, legacyAWS, legacyAzure, legacyApp)
	if kinds := policytest.Profiles(t, file, daemonService).Kinds(); len(kinds) != 0 {
		t.Errorf("Kinds() = %+v; a file that declares no kind declares none", kinds)
	}
	set := policytest.ProfiledCurrent(t, memory.New(legacySources()...), file, daemonService).Get()
	rules := set.ProxyRules()
	if err := proxyrules.Validate(rules); err != nil {
		t.Fatalf("the set's rules are not valid: %v", err)
	}
	for _, c := range []struct {
		name, way      string
		hosts, headers []string
		allow          []proxyrules.Allow
	}{
		{"GITHUB_ADMIN_PAT", proxyrules.WaySwap, []string{"api.github.com", "uploads.github.com"}, []string{"Authorization"}, nil},
		{"ADMIN_ROWS", proxyrules.WaySwap, []string{"api.example.com"}, []string{"authorization"}, []proxyrules.Allow{{Method: "GET", PathPrefix: "/v1/"}}},
		{"AIRLOCK_AWS_PROBE", proxyrules.WaySign, []string{"sts.amazonaws.com"}, []string{"authorization"}, nil},
		{"AZURE_ADMIN", proxyrules.WayExchange, []string{"login.microsoftonline.com", "management.azure.com"}, []string{"Authorization"}, nil},
		{"GITHUB_READ", proxyrules.WayMint, []string{"api.github.com"}, []string{"Authorization"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			secret := servedProfile(t, set, c.name)
			binding := rules.Lookup(c.name)
			kind := rules.KindOf(binding)
			if secret.Proxy == "" || binding == nil || kind == nil || binding.Kind != secret.Proxy || binding.Inline != nil {
				t.Fatalf("%s = %+v, bound %+v under %+v; want it behind a kind of the rules, its binding naming it", c.name, secret, binding, kind)
			}
			if secret.Way != c.way || binding.Way != c.way {
				t.Errorf("%s's way = %q, bound %q; want %q", c.name, secret.Way, binding.Way, c.way)
			}
			if !reflect.DeepEqual(kind.Hosts, c.hosts) || !reflect.DeepEqual(kind.HeaderNames(), c.headers) || !reflect.DeepEqual(kind.Allow, c.allow) || binding.Allow != nil {
				t.Errorf("%s is bound to hosts %q, headers %q, allow %+v and its own allow %+v; want its block's %q, %q, %+v and none of its own", c.name, kind.Hosts, kind.HeaderNames(), kind.Allow, binding.Allow, c.hosts, c.headers, c.allow)
			}
			if secret.ProfileDigest == "" {
				t.Errorf("%s has no fingerprint; a name behind the proxy is fingerprinted with its kind", c.name)
			}
		})
	}
	t.Run("the decision on ADMIN_ROWS is its block's allow", func(t *testing.T) {
		for _, c := range []struct {
			host, method, path string
			allowed            bool
		}{
			{"api.example.com", "GET", "/v1/things", true},
			{"api.example.com", "POST", "/v1/things", false},
			{"api.example.com", "GET", "/v2/things", false},
			{"api.github.com", "GET", "/v1/things", false},
		} {
			request := &proxyrules.Request{ConnectHost: c.host, ConnectPort: 443, SNI: c.host, HostHeader: c.host,
				Method: c.method, Path: c.path, RawPath: c.path, Headers: [][2]string{{"Authorization", "Bearer p"}}}
			if ok, why := proxyrules.Decide(rules, proxyrules.Grant{Secret: "ADMIN_ROWS", Placeholder: "p"}, "rows-v1", request); ok != c.allowed {
				t.Errorf("the decision on %s %s%s = %t (%q); want %t", c.method, c.host, c.path, ok, why, c.allowed)
			}
		}
	})
	t.Run("a stored token no block names", func(t *testing.T) {
		if secret := servedSecret(t, set, "UNPROXIED_TOKEN"); secret.Proxy != "" || rules.Lookup("UNPROXIED_TOKEN") != nil {
			t.Errorf("UNPROXIED_TOKEN = %+v, bound %+v; want it behind nothing", secret, rules.Lookup("UNPROXIED_TOKEN"))
		}
	})
	t.Run("a proxy tag naming the kind a block is served behind", func(t *testing.T) {
		kind := set.Secrets["GITHUB_ADMIN_PAT"].Proxy
		tagged := policytest.Proxied(policytest.Secret("OTHER_TOKEN", appOwner, policy.TierAgent, "other-v1"), kind)
		tagSet := policytest.ProfiledCurrent(t, memory.New(append(legacySources(), tagged)...), file, daemonService).Get()
		if refusal := refusedSecret(t, tagSet, "OTHER_TOKEN", policy.ReasonProxyKindUnknown); !strings.Contains(refusal.Detail, kind) {
			t.Errorf("the refusal's detail %q does not name the tag's value %q", refusal.Detail, kind)
		}
		servedProfile(t, tagSet, "GITHUB_ADMIN_PAT")
	})
}

// TestAProxyBlockOfAFileOfNoKindsIsFingerprintedWhole: a name behind a proxy block of a file that
// declares no kinds is served with a fingerprint (Secret.ProfileDigest) that holds every field of
// its block, as the broker before the kinds fingerprinted it, so each change of what a grant of it
// may do ends its live grants: its kind, which is the way its credential goes into a call (none
// swaps a stored value in, aws signs with it); a host added or taken away; a header added or taken
// away; a row of its allow added, or its allow taken away; and its source's judge tag. The control
// is the same block written in another order and spacing, which moves nothing.
func TestAProxyBlockOfAFileOfNoKindsIsFingerprintedWhole(t *testing.T) {
	const (
		hosts   = `"hosts": ["api.example.com", "uploads.example.com"]`
		headers = `"headers": ["Authorization"]`
		allow   = `"allow": [{"method": "GET", "pathPrefix": "/v1/"}]`
	)
	token := func() memory.Secret {
		return policytest.Secret("BLOCK_TOKEN", appOwner, policy.TierAgent, "block-v1")
	}
	served := func(t *testing.T, block string, source memory.Secret) string {
		t.Helper()
		file := policytest.ProfilesFile(`{"name": "BLOCK_TOKEN", "proxy": {` + block + `}}`)
		return servedProfile(t, policytest.ProfiledCurrent(t, memory.New(source), file, daemonService).Get(), "BLOCK_TOKEN").ProfileDigest
	}
	was := served(t, hosts+", "+headers+", "+allow, token())
	for _, c := range []struct {
		name, block string
		source      memory.Secret
	}{
		{"its kind, none to aws: the stored value is signed with, not swapped in", hosts + ", " + headers + ", " + allow + `, "kind": "aws"`, token()},
		{"a host added", `"hosts": ["api.example.com", "uploads.example.com", "files.example.com"], ` + headers + ", " + allow, token()},
		{"a host taken away", `"hosts": ["api.example.com"], ` + headers + ", " + allow, token()},
		{"a header added", hosts + `, "headers": ["Authorization", "X-Api-Key"], ` + allow, token()},
		{"its headers taken away", hosts + `, "headers": [], ` + allow, token()},
		{"a row added to its allow", hosts + ", " + headers + `, "allow": [{"method": "GET", "pathPrefix": "/v1/"}, {"method": "POST", "pathPrefix": "/v1/"}]`, token()},
		{"its allow taken away", hosts + ", " + headers, token()},
		{"its source's judge tag", hosts + ", " + headers + ", " + allow, policytest.Judged(token(), 300, "")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if is := served(t, c.block, c.source); is == was {
				t.Errorf("BLOCK_TOKEN's fingerprint is %s before and after %s; want it moved, so the change ends its live grants", was, c.name)
			}
		})
	}
	t.Run("the control: the block in another order and spacing", func(t *testing.T) {
		if is := served(t, allow+",\n  "+headers+",  "+hosts, token()); is != was {
			t.Errorf("BLOCK_TOKEN's fingerprint moved from %s to %s for the same block written another way", was, is)
		}
	})
}

// TestAProxyBlocksDigestIsTheOneItHadBeforeTheKinds pins the digest of four proxy-block profiles of
// a file that declares no kinds to the values the broker before the kinds (the parent of #5493's
// merge, 3f468fe8^) computed for the same entries, printed by its Profiles.Digest: a block of no
// kind with an allow, one of kind aws, one of kind azure, and a GitHub App's profile behind a block.
// Each request records the digest of the profile it was decided under, and a release ends a grant
// whose profile's digest moved, so a broker of this release reading the same file ends none of the
// grants the broker before it made; and since that digest holds the whole block, a change of any
// of its fields ends them (TestAProxyBlockOfAFileOfNoKindsIsFingerprintedWhole).
// If this test fails because it is brittle, delete it.
func TestAProxyBlocksDigestIsTheOneItHadBeforeTheKinds(t *testing.T) {
	profiles, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(
		`{"name": "BLOCK_TOKEN", "proxy": {"hosts": ["api.example.com", "uploads.example.com"], "headers": ["Authorization"], "allow": [{"method": "GET", "pathPrefix": "/v1/"}]}}`,
		legacyAWS, legacyAzure, legacyApp)))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"BLOCK_TOKEN":       "8645dff0bf8bdc288fa660f730202fd0a35f4c1231f41910eac0d253b4ca855e",
		"AIRLOCK_AWS_PROBE": "19b2878e60c26ec0ac8ca9340fcf7c6fd94a33fec77f79f3de88af3aba2f4623",
		"AZURE_ADMIN":       "38dea9c1e35fbbc92114e98c146dfdbc783ff1a3a9e301dd7f8edf1b63076464",
		"GITHUB_READ":       "f65349449210f1011d31b6cafc703e6723bb7f0c5a5f81796520291359c7436f",
	} {
		if got := profiles.Digest(name); got != want {
			t.Errorf("Digest(%s) = %s, want %s, the digest the broker before the kinds gave the same entry", name, got, want)
		}
	}
}

// TestAFileOfNoKindsHoldsItsProxyBlocksToTheirRules: a proxy block of a file that declares no
// kinds is held to what the broker before the kinds held it to, each refusal naming the profile
// by its index and name and the field: at least one host, each in a rules host's grammar; a kind
// of "", aws or azure, or dpop; and an allow row that names no host, a field such a block never
// had. A judge or guidance in the block is refused, naming the source's tags: a key's judge
// seconds and guidance are its own tags now, and a block's would decide nothing. The control is
// the rows' profiles as their constants write them, one file, served.
// If this test fails because it is brittle, delete it.
func TestAFileOfNoKindsHoldsItsProxyBlocksToTheirRules(t *testing.T) {
	for _, c := range []struct {
		name, profile, field string
		want                 []string
	}{
		{"a block with no hosts", `{"name": "GITHUB_ADMIN_PAT", "proxy": {"headers": ["Authorization"]}}`, "proxy.hosts", []string{"required"}},
		{"a host with a scheme", `{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["https://api.github.com"]}}`, "proxy.hosts[0]", []string{"holds a scheme"}},
		{"a kind a block never took", `{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "kind": "gcp"}}`, "proxy.kind", []string{`"gcp"`, `"", aws, azure or dpop`}},
		{"an allow row that names a host", `{"name": "OTHER_ROWS", "proxy": {"hosts": ["api.example.com"], "allow": [{"method": "GET", "pathPrefix": "/", "host": "api.example.com"}]}}`, "proxy", []string{"names the host"}},
		{"a judge", `{"name": "GITHUB_ADMIN_READ", "source": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "judge": 300}}`, "proxy.judge", []string{"GITHUB_ADMIN_PAT", policy.TagJudge + " tag"}},
		{"guidance", `{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "guidance": "grant it for the release job"}}`, "proxy.guidance", []string{"GITHUB_ADMIN_PAT", policy.TagGuidance + " tag"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(legacyRows, c.profile)))
			if err == nil {
				t.Fatalf("ParseProfiles served a file of no kinds with %s", c.name)
			}
			for _, want := range append([]string{"profiles[1]", c.field}, c.want...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not say %q", err, want)
				}
			}
		})
	}
	t.Run("the control: each block as its constant writes it", func(t *testing.T) {
		if _, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(legacyRows, legacyPAT, legacyAWS, legacyAzure, legacyApp))); err != nil {
			t.Fatalf("ParseProfiles of a file of valid blocks: %v", err)
		}
	})
}

// TestEachBlockOfAFileOfNoKindsIsBehindAKindOfItsOwn: the kind a block is served behind is named
// for its profile, one for each name, so two profiles whose names a reading that dropped
// underscores, digits or letters' cases would run together (AB and A_B, TOKEN_2 and TOKENQC, AX_B
// and A_XB, X1 and X_1), and a dotted name beside the names a reading that dropped its dot or its
// hyphen, or took its dot for an underscore, would run it together with (github.a-b, github.ab and
// GITHUB_AB), are each behind a kind of their own, holding their own block's host, never the
// other's. The rules are valid: each name is one lowercase word, held once.
func TestEachBlockOfAFileOfNoKindsIsBehindAKindOfItsOwn(t *testing.T) {
	names := []string{"AB", "A_B", "TOKEN_2", "TOKENQC", "AX_B", "A_XB", "X1", "X_1", "github.a-b", "github.ab", "GITHUB_AB"}
	entries := make([]string, len(names))
	for i, name := range names {
		entries[i] = `{"name": "` + name + `", "proxy": {"hosts": ["h` + strconv.Itoa(i) + `.example.com"]}}`
	}
	profiles, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(entries...)))
	if err != nil {
		t.Fatalf("ParseProfiles: %v", err)
	}
	rules := profiles.FileRules()
	if err := proxyrules.Validate(rules); err != nil {
		t.Fatalf("the rules of a file of blocks are not valid: %v", err)
	}
	held := map[string]string{}
	for i, name := range names {
		kind := policy.ProfileKind(profiles.Lookup(name), "")
		if other, taken := held[kind]; taken {
			t.Errorf("%s and %s are both behind the kind %q", other, name, kind)
		}
		held[kind] = name
		if k := rules.Kind(kind); k == nil || !reflect.DeepEqual(k.Hosts, []string{"h" + strconv.Itoa(i) + ".example.com"}) {
			t.Errorf("%s is behind %q, of hosts %+v; want its own block's", name, kind, k)
		}
	}
}

// TestAFileOfKindsServesItsProfilesByTheKinds: a file that declares kinds is read by its kinds
// alone. A profile whose proxy string names a kind is behind that kind of the file, in its
// source's way, and the rules hold the file's kinds and no other.
// If this test fails because it is brittle, delete it.
func TestAFileOfKindsServesItsProfilesByTheKinds(t *testing.T) {
	file := policytest.KindsFile(`{"name": "GITHUB_ADMIN_PAT", "proxy": "github"}`, readProfile)
	declared := policytest.Profiles(t, file, daemonService).Kinds()
	if len(declared) != 6 {
		t.Fatalf("Kinds() = %+v; want the file's 6", declared)
	}
	set := policytest.ProfiledCurrent(t, memory.New(policytest.Secret("GITHUB_ADMIN_PAT", appOwner, policy.TierAgent, "pat-v1"), appSource()), file, daemonService).Get()
	rules := set.ProxyRules()
	if !reflect.DeepEqual(rules.Kinds, declared) {
		t.Errorf("the rules' kinds = %+v; want the file's %+v", rules.Kinds, declared)
	}
	for name, way := range map[string]string{"GITHUB_ADMIN_PAT": proxyrules.WaySwap, "GITHUB_READ": proxyrules.WayMint} {
		secret := servedProfile(t, set, name)
		want := proxyrules.Binding{Name: name, Kind: "github", Way: way}
		if binding := rules.Lookup(name); secret.Proxy != "github" || binding == nil || !reflect.DeepEqual(*binding, want) {
			t.Errorf("%s = %+v, bound %+v; want it behind github, bound %+v", name, secret, binding, want)
		}
	}
}

func TestAFileOfKindsAlsoServesLegacyProxyBlocks(t *testing.T) {
	for _, c := range []struct{ name, profile string }{
		{"GITHUB_ADMIN_PAT", legacyPAT},
		{"AIRLOCK_AWS_PROBE", legacyAWS},
		{"AZURE_ADMIN", legacyAzure},
	} {
		t.Run(c.name, func(t *testing.T) {
			for reader, read := range map[string]func([]byte) (policy.Profiles, error){"ParseProfiles": policy.ParseProfiles, "DecodeProfiles": policy.DecodeProfiles} {
				legacy, err := read([]byte(policytest.ProfilesFile(c.profile)))
				if err != nil {
					t.Fatalf("%s of a file of no kinds: %v", reader, err)
				}
				mixed, err := read([]byte(policytest.KindsFile(readProfile, c.profile)))
				if err != nil {
					t.Fatalf("%s of a mixed file: %v", reader, err)
				}
				kind := policy.ProfileKind(legacy.Lookup(c.name), "")
				if got := policy.ProfileKind(mixed.Lookup(c.name), ""); kind == "" || got != kind {
					t.Errorf("%s serves %s behind %q, want its legacy kind %q", reader, c.name, got, kind)
				}
				rules := mixed.FileRules()
				if len(mixed.Kinds()) != 6 || len(rules.Kinds) != 7 || !reflect.DeepEqual(rules.Kinds[:6], mixed.Kinds()) {
					t.Errorf("%s mixed rules = %+v, want the file's 6 declared kinds followed by the derived kind", reader, rules.Kinds)
				}
				if mixed.LegacyProxy(c.name) == nil || rules.Lookup(c.name) != nil || rules.Kind(kind) == nil || !reflect.DeepEqual(rules.Kind(kind), legacy.FileRules().Kind(kind)) {
					t.Errorf("%s mixed rules = %+v, want the same legacy kind before binding the stored source", reader, rules)
				}
				if want, got := legacy.Digest(c.name), mixed.Digest(c.name); want == "" || got != want {
					t.Errorf("%s digest in a mixed file = %q, want legacy-only digest %q", reader, got, want)
				}
			}
		})
	}
}

func TestMixedProfilesRefuseMalformedProxyDefinitions(t *testing.T) {
	const (
		named   = `{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}`
		kinds   = `[` + named + `,{"name":"eqxample","hosts":["other.example.test"],"ways":["swap"]}]`
		block   = `{"hosts":["legacy.example.test"]}`
		legacy  = `{"name":"OTHER_LEGACY","proxy":` + block + `}`
		example = `{"name":"EXAMPLE","proxy":` + block + `}`
	)
	for _, row := range []struct {
		name, profile, want string
	}{
		{"block before name", `{"name":"LEGACY_TOKEN","proxy":` + block + `,"proxy":"example"}`, "proxy is written more than once"},
		{"name before block", `{"name":"LEGACY_TOKEN","proxy":"example","proxy":` + block + `}`, "proxy is written more than once"},
		{"null before block", `{"name":"LEGACY_TOKEN","proxy":null,"Proxy":` + block + `}`, "proxy is written more than once"},
		{"unsupported block kind", `{"name":"LEGACY_TOKEN","proxy":{"hosts":["legacy.example.test"],"kind":"unknown"}}`, `proxy.kind is "unknown"`},
		{"explicit kind collides with derived kind", example, `proxy derives kind "eqxample", which the file already declares`},
		{"proxy string names a derived kind", `{"name":"EXAMPLE_READ","proxy":"otherxlegacy"}`, `proxy names the kind "otherxlegacy", which the file's kinds do not declare`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(policytest.KindsFileOf(kinds, legacy, row.profile)))
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("ParseProfiles = %v, want an error containing %q", err, row.want)
			}
		})
	}
	t.Run("different declared and derived names", func(t *testing.T) {
		profiles, err := policy.ParseProfiles([]byte(policytest.KindsFileOf("["+named+"]", example)))
		if err != nil {
			t.Fatalf("ParseProfiles of EXAMPLE with the declared kind example: %v", err)
		}
		profile := profiles.Lookup("EXAMPLE")
		if profile == nil {
			t.Fatal("ParseProfiles lost the EXAMPLE legacy profile")
		}
		if kind := policy.ProfileKind(profile, ""); kind != "eqxample" {
			t.Errorf("EXAMPLE's derived kind = %q, want eqxample", kind)
		}
		if declared := profiles.Kinds(); len(declared) != 1 || declared[0].Name != "example" {
			t.Errorf("declared kinds = %+v, want example", declared)
		}
	})
}

func TestDecodeProfilesKeepsRepeatedProxyForComparison(t *testing.T) {
	const (
		kinds   = `[{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}]`
		profile = `{"name":"EXAMPLE_READ","proxy":null,"proxy":{"hosts":["legacy.example.test"]}}`
	)
	file := []byte(policytest.KindsFileOf(kinds, profile))
	decoded, err := policy.DecodeProfiles(file)
	if err != nil {
		t.Fatalf("DecodeProfiles of the old file: %v", err)
	}
	const name = "EXAMPLE_READ"
	if block := decoded.LegacyProxy(name); block == nil || !reflect.DeepEqual(block.Hosts, []string{"legacy.example.test"}) {
		t.Fatalf("DecodeProfiles lost the old file's block: %+v", block)
	}
	if got := policy.ProfileKind(decoded.Lookup(name), ""); got != "" {
		t.Errorf("DecodeProfiles put the repeated block behind %q", got)
	}
	if _, err := policy.ParseProfiles(file); err == nil || !strings.Contains(err.Error(), "proxy is written more than once") {
		t.Errorf("ParseProfiles = %v, want a repeated proxy refusal", err)
	}
}

func TestParseProfilesRefusesRepeatedTopLevelProfiles(t *testing.T) {
	const (
		kinds = `[{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}]`
		block = `[{"name":"LEGACY_TOKEN","proxy":null,"Proxy":{"hosts":["legacy.example.test"]}}]`
		plain = `[{"name":"LEGACY_TOKEN"}]`
	)
	for _, row := range []struct{ name, members string }{
		{"same spelling", `"profiles":` + block + `,"profiles":` + plain},
		{"lowercase first", `"profiles":` + block + `,"Profiles":` + plain},
		{"capitalized first", `"Profiles":` + block + `,"profiles":` + plain},
		{"block in the later list", `"profiles":` + plain + `,"Profiles":` + block},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := []byte(`{"kinds":` + kinds + `,` + row.members + `}`)
			decoded, err := policy.DecodeProfiles(file)
			if err != nil {
				t.Fatalf("DecodeProfiles of the old file: %v", err)
			}
			if held := decoded.LegacyProxy("LEGACY_TOKEN"); held == nil || !reflect.DeepEqual(held.Hosts, []string{"legacy.example.test"}) {
				t.Fatalf("DecodeProfiles lost the old file's block: %+v", held)
			}
			if _, err := policy.ParseProfiles(file); err == nil || !strings.Contains(err.Error(), `"profiles" is written more than once`) {
				t.Errorf("ParseProfiles = %v, want a repeated top-level profiles refusal", err)
			}
		})
	}

	file := []byte(`{"namespaces":["sample"],"Namespaces":["sample"],"Profiles":[{"name":"LEGACY_TOKEN","proxy":{"hosts":["legacy.example.test"]}}]}`)
	profiles, err := policy.ParseProfiles(file)
	if err != nil || profiles.LegacyProxy("LEGACY_TOKEN") == nil {
		t.Errorf("ParseProfiles of one capitalized profiles member with repeated namespaces = %v, want the legacy block", err)
	}
}

func TestParseProfilesRefusesRepeatedProfilesHidingAliasOverride(t *testing.T) {
	const alias = `[{"name":"EXAMPLE_ALIAS","source":"EXAMPLE_SOURCE","loginAlias":true,"tier":null}]`
	file := []byte(`{"Profiles":` + alias + `,"profiles":[{"name":"EXAMPLE_ALIAS"}]}`)
	decoded, err := policy.DecodeProfiles(file)
	if err != nil {
		t.Fatalf("DecodeProfiles of the old alias file: %v", err)
	}
	if held := decoded.Lookup("EXAMPLE_ALIAS"); held == nil || !held.LoginAlias || held.Source != "EXAMPLE_SOURCE" {
		t.Fatalf("DecodeProfiles of the old alias file gave %+v, want the alias of EXAMPLE_SOURCE", held)
	}
	if _, err := policy.ParseProfiles(file); err == nil || !strings.Contains(err.Error(), `"profiles" is written more than once`) {
		t.Errorf("ParseProfiles of the repeated list = %v, want a repeated top-level profiles refusal", err)
	}
	if _, err := policy.ParseProfiles([]byte(`{"profiles":` + alias + `}`)); err == nil || !strings.Contains(err.Error(), "tier is written on a login alias") {
		t.Errorf("ParseProfiles of one list = %v, want the null tier override refused", err)
	}
}

func TestLegacyProxyBlockRefusesTaggedSource(t *testing.T) {
	const (
		kinds    = `[{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}]`
		legacy   = `{"name":"EXAMPLE_READ","source":"EXAMPLE_SOURCE","proxy":{"hosts":["legacy.example.test"]}}`
		explicit = `{"name":"EXAMPLE_READ","source":"EXAMPLE_SOURCE","proxy":"example"}`
	)
	plain := policytest.Secret("EXAMPLE_SOURCE", appOwner, policy.TierAgent, "example-value")
	tagged := policytest.Proxied(policytest.Secret("EXAMPLE_SOURCE", appOwner, policy.TierAgent, "example-value"), "example")
	set := kindsProfiled(t, kinds, []memory.Secret{tagged}, legacy)
	refusal := refusedProfile(t, set, "EXAMPLE_READ", policy.ReasonProxyKindConflict)
	for _, want := range []string{"legacy proxy block", "EXAMPLE_SOURCE", "proxy", "example"} {
		if !strings.Contains(refusal.Detail, want) {
			t.Errorf("refusal %q does not contain %q", refusal.Detail, want)
		}
	}
	if hosts := kindsProfiled(t, kinds, []memory.Secret{plain}, legacy).ProxyRules().HostsOf("EXAMPLE_READ"); !reflect.DeepEqual(hosts, []string{"legacy.example.test"}) {
		t.Errorf("untagged source uses hosts %q, want [legacy.example.test]", hosts)
	}
	if hosts := kindsProfiled(t, kinds, []memory.Secret{tagged}, explicit).ProxyRules().HostsOf("EXAMPLE_READ"); !reflect.DeepEqual(hosts, []string{"explicit.example.test"}) {
		t.Errorf("explicit profile of a tagged source uses hosts %q, want [explicit.example.test]", hosts)
	}
}
