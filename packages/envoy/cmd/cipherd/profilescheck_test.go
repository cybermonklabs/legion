package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const twoProfiles = `{"kinds": [
  {"name": "github", "hosts": ["api.github.com", "github.com"], "ways": ["swap"]},
  {"name": "openai", "hosts": ["api.openai.com"], "headers": ["authorization", "x-api-key"], "ways": ["swap"]}
], "profiles": [
  {"name": "GITHUB_ADMIN_PAT"},
  {"name": "OPENAI", "tier": "agent", "proxy": "openai"}
]}`

func runCheck(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runProfilesCheck(args, &stdout, &stderr)
	t.Logf("broker profiles check %s = exit %d\nstdout:\n%sstderr:\n%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckReportsAWholeFileAsAdded(t *testing.T) {
	t.Parallel()
	path := profilesFile(t, twoProfiles)
	code, stdout, stderr := runCheck(t, path)
	wantErr := "profiles check: " + path + ": UNKNOWN: not read (no --secrets-json): the kind of 1 profile, its source's proxy tag; nothing it read is refused\n"
	if code != exitUnknown || stderr != wantErr {
		t.Fatalf("a valid file whose one profile's kind is unread = exit %d with stderr %q, want exit %d and %q", code, stderr, exitUnknown, wantErr)
	}
	want := fmt.Sprintf(`profiles check: %s is valid: 2 profiles and 2 kinds
profiles check: UNKNOWN: profile "GITHUB_ADMIN_PAT": its kind is its source GITHUB_ADMIN_PAT's proxy tag, which was not read (no --secrets-json), so it was held to no kind
profiles check: compared against an empty profiles file, so every kind and profile reads as added
kind "github": added
kind "github": hosts api.github.com
kind "github": hosts github.com
kind "github": headers authorization
kind "github": variables none
kind "github": ways swap
kind "github": allow any method and path
kind "github": placeholder_prefix the default, agent-secrets-placeholder-
kind "github": max_grant none
kind "openai": added
kind "openai": hosts api.openai.com
kind "openai": headers authorization
kind "openai": headers x-api-key
kind "openai": variables none
kind "openai": ways swap
kind "openai": allow any method and path
kind "openai": placeholder_prefix the default, agent-secrets-placeholder-
kind "openai": max_grant none
profile "GITHUB_ADMIN_PAT": added
profile "GITHUB_ADMIN_PAT": source GITHUB_ADMIN_PAT
profile "GITHUB_ADMIN_PAT": loginAlias no
profile "GITHUB_ADMIN_PAT": tier the source's
profile "GITHUB_ADMIN_PAT": requesters the source's
profile "GITHUB_ADMIN_PAT": maxGrant the source's
profile "GITHUB_ADMIN_PAT": proxy none
profile "GITHUB_ADMIN_PAT": allow none
profile "GITHUB_ADMIN_PAT": github none
profile "GITHUB_ADMIN_PAT": google none
profile "GITHUB_ADMIN_PAT": proxy block none
profile "OPENAI": added
profile "OPENAI": source OPENAI
profile "OPENAI": loginAlias no
profile "OPENAI": tier agent
profile "OPENAI": requesters the source's
profile "OPENAI": maxGrant the source's
profile "OPENAI": proxy openai
profile "OPENAI": allow none
profile "OPENAI": github none
profile "OPENAI": google none
profile "OPENAI": proxy block none
`, path)
	if stdout != want {
		t.Fatalf("the report is\n%s\nwant\n%s", stdout, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProfilesCheckPrintsTheNamespaces(t *testing.T) {
	t.Parallel()
	now := profilesFile(t, `{"generation": 1, "namespaces": ["legion", "acme"], "profiles": []}`)
	without := profilesFile(t, `{"profiles": []}`)
	old := profilesFile(t, `{"namespaces": ["acme", "old"], "profiles": []}`)
	check := func(t *testing.T, args ...string) []string {
		t.Helper()
		code, stdout, stderr := runCheck(t, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("broker profiles check %s = exit %d with stderr %q; want exit 0", strings.Join(args, " "), code, stderr)
		}
		return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	}
	namespaceLines := func(lines []string) []string {
		var held []string
		for _, line := range lines {
			if strings.HasPrefix(line, "namespace ") {
				held = append(held, line)
			}
		}
		return held
	}
	valid := "profiles check: " + now + " is valid: 0 profiles and 0 kinds"
	declares := "profiles check: " + now + " declares the namespaces acme, legion"

	alone := check(t, now)
	if want := []string{valid, declares, "profiles check: compared against an empty profiles file, so every kind and profile reads as added", `namespace "acme": added`, `namespace "legion": added`}; !slices.Equal(alone, want) {
		t.Errorf("the report of the file alone is\n%s\nwant\n%s", strings.Join(alone, "\n"), strings.Join(want, "\n"))
	}
	for _, c := range []struct {
		against string
		want    []string
	}{
		{without, []string{`namespace "acme": added`, `namespace "legion": added`}},
		{old, []string{`namespace "legion": added`, `namespace "old": removed`}},
		{now, nil},
	} {
		lines := check(t, append([]string{now, "--against", c.against}, configFlags(t)...)...)
		if len(lines) < 2 || lines[0] != valid || lines[1] != declares {
			t.Errorf("--against %s: the report opens\n%s\nwant the is-valid line and then the namespaces line:\n%s\n%s", c.against, strings.Join(lines, "\n"), valid, declares)
		}
		if got := namespaceLines(lines); !slices.Equal(got, c.want) {
			t.Errorf("--against %s: the namespace lines are %q; want %q", c.against, got, c.want)
		}
		if changed := !slices.Contains(lines, "profiles check: nothing changed"); changed != (c.want != nil) {
			t.Errorf("--against %s: the report says something changed: %t; want %t:\n%s", c.against, changed, c.want != nil, strings.Join(lines, "\n"))
		}
	}
	for _, line := range check(t, without) {
		if strings.HasPrefix(line, "namespace ") || strings.Contains(line, " declares the namespaces") {
			t.Errorf("a file that declares no namespace prints %q; want no namespace line", line)
		}
	}
}

func TestProfilesCheckHoldsOneLiveTokenTagRules(t *testing.T) {
	t.Parallel()
	source := policytest.TypeSecret("GOOGLE_ACCOUNT", "alice@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	source.Tags[policy.TagOneLiveToken] = "true"
	tags := gcloudList(t, []memory.Secret{source})
	const kinds = `[{"name":"gcp","hosts":["*.googleapis.com"],"ways":["mint"]}]`
	path := profilesFile(t, policytest.KindsFileOf(kinds, `{"name":"GOOGLE_PROFILE","source":"GOOGLE_ACCOUNT","proxy":"gcp"}`))
	if code, _, stderr := runCheck(t, path, "--secrets-json", tags); code != 1 || !strings.Contains(stderr, "one-live-token-proxy") {
		t.Fatalf("proxied profile check = %d, %s; want one-live-token-proxy", code, stderr)
	}
	path = profilesFile(t, policytest.KindsFileOf(kinds, `{"name":"GOOGLE_PROFILE","source":"GOOGLE_ACCOUNT"}`))
	// operate.md ("Ordering a profiles change") documents exit 3 for an UNKNOWN, so the test holds the
	// literal 3 rather than exitUnknown, which a renumbering would move with it.
	if code, _, stderr := runCheck(t, path, "--secrets-json", tags); code != 3 || !strings.Contains(stderr, "bindings and account aliases were not checked") {
		t.Fatalf("direct profile check = %d, %s; want unchecked account bindings", code, stderr)
	}
	source.Tags[policy.TagOneLiveToken] = "false"
	tags = gcloudList(t, []memory.Secret{source})
	if code, _, stderr := runCheck(t, path, "--secrets-json", tags); code != 1 || !strings.Contains(stderr, "one-live-token-malformed") {
		t.Fatalf("invalid tag profile check = %d, %s; want one-live-token-malformed", code, stderr)
	}
}

// refusalLine is one refusal `profiles check` writes, read back into its parts: the subject
// ("secret" or "profile"), the name, the reason code and the detail after it, "" for none.
type refusalLine struct{ subject, name, reason, detail string }

// readRefusal reads one refusal written after "profiles check: <path>: ".
func readRefusal(t *testing.T, line, path string) refusalLine {
	t.Helper()
	rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "profiles check: "+path+": ")
	if !ok {
		t.Fatalf("stderr line %q is no refusal of %s", line, path)
	}
	subject, rest, _ := strings.Cut(rest, " ")
	quoted, rest, _ := strings.Cut(rest, ": ")
	name, err := strconv.Unquote(quoted)
	if err != nil {
		t.Fatalf("stderr line %q names no quoted name: %v", line, err)
	}
	reason, detail, _ := strings.Cut(rest, ": ")
	return refusalLine{subject, name, reason, detail}
}

// TestProfilesCheckUsesOneLiveTokenAccountBindings: with --secrets-json and a --config descriptor,
// the check holds the store's tags to the descriptor's account rules: a tagged secret with no
// binding, an untagged secret bound to the tagged secret's account, and a name whose
// BROKER_SERVICE_ACCOUNT_MINT_SOURCES entry, a member of the descriptor, names that account. Each
// refusal is read back into its subject, name and reason, and the detail is held to each value the
// check computes (the account, the tagged secret, the name), never to its sentence. The control: a
// minting source that names an untagged account passes. Without --config, the check says, for
// each tagged secret alone, that the minting sources were not checked, naming the flag that gives
// them; so it does with a --config descriptor of version 1 or 2, which holds no minting sources,
// where a configuration this version refuses passes.
func TestProfilesCheckUsesOneLiveTokenAccountBindings(t *testing.T) {
	t.Parallel()
	const account = "test-robot@example-project.iam.gserviceaccount.com"
	source := policytest.TypeSecret("GOOGLE_ACCOUNT", "alice@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	source.Tags[policy.TagOneLiveToken] = "true"
	alias := policytest.TypeSecret("GOOGLE_ALIAS", "alice@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	tags := gcloudList(t, []memory.Secret{source, alias})
	path := profilesFile(t, `{"generation":2,"profiles":[{"name":"GOOGLE_PROFILE","source":"GOOGLE_ACCOUNT"}]}`)
	old := profilesFile(t, `{"generation":1,"profiles":[]}`)
	descriptor := func(t *testing.T, bindings, mintSources string) string {
		t.Helper()
		settings := withSettings(map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": bindings, "BROKER_SERVICE_ACCOUNT_MINT_SOURCES": mintSources})
		inputs, err := config.LoadPolicyInputs(func(name string) string { return settings[name] })
		if err != nil {
			t.Fatal(err)
		}
		line, err := descriptorLine(inputs)
		if err != nil {
			t.Fatal(err)
		}
		return writeTempFile(t, "descriptor.json", line)
	}
	baseline := descriptor(t, "GOOGLE_ACCOUNT="+account, "")
	valid := "GOOGLE_ACCOUNT=" + account + " GOOGLE_ALIAS=other-robot@example-project.iam.gserviceaccount.com"
	// want is one refusal the check must write: its subject, name and reason, and each value its
	// detail must name.
	type want struct {
		subject, name, reason string
		names                 []string
	}
	for _, test := range []struct {
		name, bindings, mintSources string
		// refusals is the exact set of refusals the check writes, by subject and then name, and
		// nil for a check that passes.
		refusals []want
	}{
		{name: "valid", bindings: valid},
		{name: "missing_binding", refusals: []want{
			{"profile", "GOOGLE_PROFILE", policy.ReasonProfileSourceMissing, []string{"GOOGLE_ACCOUNT", policy.ReasonOneLiveTokenBinding}},
			{"secret", "GOOGLE_ACCOUNT", policy.ReasonOneLiveTokenBinding, nil},
		}},
		{name: "untagged_alias", bindings: "GOOGLE_ACCOUNT=" + account + " GOOGLE_ALIAS=" + account, refusals: []want{
			{"secret", "GOOGLE_ALIAS", policy.ReasonOneLiveTokenAccount, nil},
		}},
		{name: "mint_source_of_an_untagged_account", bindings: valid, mintSources: "GOOGLE_ALIAS=third-robot@example-project.iam.gserviceaccount.com"},
		{name: "mint_source_of_the_tagged_account", bindings: valid, mintSources: "GOOGLE_ALIAS=" + account, refusals: []want{
			{"secret", "GOOGLE_ALIAS", policy.ReasonOneLiveTokenMintSource, []string{account, "GOOGLE_ALIAS", "GOOGLE_ACCOUNT"}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, stdout, stderr := runCheck(t, path, "--secrets-json", tags, "--against", old, "--config", descriptor(t, test.bindings, test.mintSources), "--against-config", baseline)
			if test.refusals == nil {
				if code != 0 || stderr != "" || !strings.Contains(stdout, "is valid") || strings.Contains(stdout, "BROKER_SERVICE_ACCOUNT_MINT_SOURCES") {
					t.Errorf("configured check = exit %d, stdout %q, stderr %q; want success, no unknowns, and no line on the minting sources the descriptor gave", code, stdout, stderr)
				}
				return
			}
			var got []refusalLine
			for line := range strings.Lines(stderr) {
				got = append(got, readRefusal(t, line, path))
			}
			slices.SortFunc(got, func(a, b refusalLine) int {
				return cmp.Or(strings.Compare(a.subject, b.subject), strings.Compare(a.name, b.name))
			})
			if code != 1 || stdout != "" || len(got) != len(test.refusals) {
				t.Fatalf("configured check = exit %d, stdout %q, refusals %+v; want exit 1 and the %d refusals %+v", code, stdout, got, len(test.refusals), test.refusals)
			}
			for i, w := range test.refusals {
				if got[i].subject != w.subject || got[i].name != w.name || got[i].reason != w.reason {
					t.Errorf("refusal %d = %s %q %s; want %s %q %s", i, got[i].subject, got[i].name, got[i].reason, w.subject, w.name, w.reason)
				}
				for _, value := range w.names {
					if !strings.Contains(got[i].detail, value) {
						t.Errorf("refusal %d's detail %q does not name %s", i, got[i].detail, value)
					}
				}
			}
		})
	}
	// mintSourceLines are the lines of stdout that say the minting sources were not checked.
	mintSourceLines := func(stdout string) []string {
		var lines []string
		for line := range strings.Lines(stdout) {
			if strings.Contains(line, "BROKER_SERVICE_ACCOUNT_MINT_SOURCES") {
				lines = append(lines, line)
			}
		}
		return lines
	}
	t.Run("no_configuration", func(t *testing.T) {
		code, stdout, _ := runCheck(t, path, "--secrets-json", tags)
		notChecked := mintSourceLines(stdout)
		if code != exitUnknown || len(notChecked) != 1 || !strings.Contains(notChecked[0], `"GOOGLE_ACCOUNT"`) || !strings.Contains(notChecked[0], "--"+configFlag) {
			t.Errorf("check without --config = exit %d, minting-source lines %q; want exit %d and one line that names GOOGLE_ACCOUNT and --%s", code, notChecked, exitUnknown, configFlag)
		}
	})
	// A descriptor of a version before service_account_mint_sources holds no minting sources: the
	// same configuration, whose minting source names the tagged account and is refused at this
	// version, passes at version 1 or 2, with one line saying the minting sources were not
	// checked and the exit status the bindings alone decide.
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("version_%d_configuration", version), func(t *testing.T) {
			current := descriptor(t, valid, "GOOGLE_ALIAS="+account)
			if code, _, stderr := runCheck(t, path, "--secrets-json", tags, "--against", old, "--config", current, "--against-config", baseline); code != 1 || !strings.Contains(stderr, policy.ReasonOneLiveTokenMintSource) {
				t.Fatalf("precondition: at descriptor_version %d the check = exit %d, stderr %q; want exit 1 and %s", policy.DescriptorVersion, code, stderr, policy.ReasonOneLiveTokenMintSource)
			}
			older := rewrittenDescriptor(t, current, true, func(members, inputs map[string]json.RawMessage) {
				members["descriptor_version"] = json.RawMessage(strconv.Itoa(version))
				delete(inputs, mintSourcesMember)
				if version < 2 {
					delete(inputs, "azure_login_secret")
				}
			})
			code, stdout, stderr := runCheck(t, path, "--secrets-json", tags, "--against", old, "--config", older, "--against-config", older)
			notChecked := mintSourceLines(stdout)
			if code != 0 || stderr != "" || len(notChecked) != 1 || !strings.Contains(notChecked[0], `"GOOGLE_ACCOUNT"`) || !strings.Contains(notChecked[0], "--"+configFlag) {
				t.Errorf("check with a descriptor_version %d --config = exit %d, stderr %q, minting-source lines %q; want exit 0, no stderr, and one line that names GOOGLE_ACCOUNT and --%s", version, code, stderr, notChecked, configFlag)
			}
		})
	}
}

func TestTheProfilesCheckHoldsTheLimitsAtTheMint(t *testing.T) {
	t.Parallel()
	const file = `{"namespaces": ["legion"], "kinds": [
  {"name": "github", "hosts": ["api.github.com"], "ways": ["swap", "mint"], "allow": [{"method": "GET", "pathPrefix": "/repos/"}]},
  {"name": "slack", "hosts": ["slack.com"], "ways": ["swap"]},
  {"name": "gcp", "hosts": ["*.googleapis.com"], "ways": ["mint"]}
], "profiles": [
  {"name": "github.legion.verdict", "source": "github.legion",
   "github": {"accounts": ["acme"], "permissions": {"checks": "write", "metadata": "read"}, "value": "token"}},
  %s
]}`
	const googleBlock = `"google": {"scopes": ["devstorage.read_only"]}`
	github := policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	github.Tags[policy.TagGitHubOwners] = "acme"
	slack := policytest.Secret("SLACK_BOT", "alice@example.com", policy.TierAgent, "value")
	login := policytest.TypeSecret("GOOGLE_LOGIN", "alice@example.com", policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	account := policytest.TypeSecret("GOOGLE_ACCOUNT", "alice@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	account.Tags[policy.TagScopes] = "devstorage.read_only"
	tags := gcloudList(t, []memory.Secret{
		policytest.Proxied(github, "github"), policytest.Proxied(slack, "slack"),
		policytest.Proxied(login, "gcp"), policytest.Proxied(account, "gcp"),
	})

	t.Run("the GitHub block and kind allow are separate", func(t *testing.T) {
		path := profilesFile(t, fmt.Sprintf(file, `{"name": "SLACK_BOT"}`))
		code, stdout, stderr := runCheck(t, path, "--secrets-json", tags)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d, stderr %q; want exit 0 and no stderr", code, stderr)
		}
		lines := strings.Split(stdout, "\n")
		for _, want := range []string{
			`profile "github.legion.verdict": github.accounts acme`,
			`profile "github.legion.verdict": github.permissions checks write`,
			`profile "github.legion.verdict": github.permissions metadata read`,
			`profile "github.legion.verdict": github.value token`,
			`profile "github.legion.verdict": allow none`,
		} {
			if !slices.Contains(lines, want) {
				t.Errorf("report is missing %q", want)
			}
		}
		if want := `kind "github": allow GET /repos/`; !slices.Contains(lines, want) || strings.Count(stdout, "GET /repos/") != 1 {
			t.Errorf("report should mention GET /repos/ only on the kind's line %q", want)
		}
	})
	t.Run("a Slack profile with a GitHub block", func(t *testing.T) {
		path := profilesFile(t, fmt.Sprintf(file, `{"name": "SLACK_BOT", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`))
		code, stdout, stderr := runCheck(t, path, "--secrets-json", tags)
		namesKindAndWays := slices.ContainsFunc(strings.Split(stderr, "\n"), func(line string) bool {
			return strings.Contains(line, `profile "SLACK_BOT": profile-block-mismatch:`) &&
				strings.Contains(line, "kind slack") && strings.Contains(line, "ways (swap)")
		})
		if code != 1 || stdout != "" || !namesKindAndWays {
			t.Fatalf("exit %d, stderr %q; want exit 1, no report and a block mismatch naming the slack kind and its swap way", code, stderr)
		}
	})
	t.Run("a Google login profile with a Google block", func(t *testing.T) {
		path := profilesFile(t, fmt.Sprintf(file, `{"name": "GOOGLE_LOGIN", `+googleBlock+`}`))
		code, stdout, stderr := runCheck(t, path, "--secrets-json", tags)
		if code != 1 || stdout != "" || !strings.Contains(stderr, `profile "GOOGLE_LOGIN": profile-block-mismatch: a google block on a google-login source`) {
			t.Fatalf("exit %d, stderr %q; want exit 1, no report and a block mismatch naming the google-login source type", code, stderr)
		}
	})
	t.Run("a Google service account profile with a Google block", func(t *testing.T) {
		path := profilesFile(t, fmt.Sprintf(file, `{"name": "GOOGLE_ACCOUNT", `+googleBlock+`}`))
		code, _, stderr := runCheck(t, path, "--secrets-json", tags)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d, stderr %q; want exit 0 and no stderr", code, stderr)
		}
	})
}

func TestProfilesCheckRefusesAFileTheBrokerWouldNotServe(t *testing.T) {
	t.Parallel()
	const dpop = `"hosts": ["dispatch.test"], "headers": ["Authorization"], "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}], "kind": "dpop"`
	for _, c := range []struct {
		name string
		body string
		want []string
	}{
		{
			"a legacy proxy block with a host-specific allow row",
			`{"kinds":[{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}],"profiles":[{"name":"EXAMPLE_READ","proxy":{"hosts":["legacy.example.test"],"allow":[{"method":"GET","pathPrefix":"/","host":"legacy.example.test"}]}}]}`,
			[]string{`profiles[0] "EXAMPLE_READ"`, "proxy", "names the host", "legacy.example.test"},
		},
		{
			"an azure proxy block with a host scheme",
			`{"kinds":[{"name":"example","hosts":["explicit.example.test"],"ways":["swap"]}],"profiles":[{"name":"AZURE_EXAMPLE","proxy":{"hosts":["https://legacy.example.test"],"kind":"azure"}}]}`,
			[]string{`profiles[0] "AZURE_EXAMPLE"`, "proxy.hosts[0]", "holds a scheme"},
		},
		{
			"a proxy block of a kind no block took, in a file of no kinds",
			`{"profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "kind": "gcp"}}]}`,
			[]string{`profiles[0] "GITHUB_ADMIN_PAT"`, `proxy.kind is "gcp"`, `a proxy block's kind is "", aws, azure or dpop`},
		},
		{
			"a judge in a proxy block of a file of no kinds",
			`{"profiles": [{"name": "GITHUB_ADMIN_READ", "source": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "judge": 900}}]}`,
			[]string{`profiles[0] "GITHUB_ADMIN_READ"`, "proxy.judge", "its own judge tag", "the source, GITHUB_ADMIN_PAT"},
		},
		{
			"a judge in a dpop block",
			`{"profiles": [{"name": "RESULTS_TOKEN", "proxy": {` + dpop + `, "judge": 600}}]}`,
			[]string{`profiles[0] "RESULTS_TOKEN"`, "proxy.judge", "has no judge"},
		},
		{
			"guidance in a dpop block",
			`{"profiles": [{"name": "RESULTS_TOKEN", "proxy": {` + dpop + `, "guidance": "grant for the release job"}}]}`,
			[]string{`profiles[0] "RESULTS_TOKEN"`, "proxy.guidance", "has no judge"},
		},
		{
			"a dpop block with no host",
			`{"profiles": [{"name": "RESULTS_TOKEN", "proxy": {"headers": ["Authorization"], "kind": "dpop"}}]}`,
			[]string{`profiles[0] "RESULTS_TOKEN"`, "proxy.hosts", "required"},
		},
		{
			"a kind with no host",
			`{"kinds": [{"name": "slack", "hosts": [], "ways": ["swap"]}], "profiles": []}`,
			[]string{`kinds[0] "slack"`, "no host"},
		},
		{
			"a proxy string naming no kind of the file",
			`{"kinds": [], "profiles": [{"name": "OPENAI", "proxy": "openai"}]}`,
			[]string{`profiles[0] "OPENAI"`, `names the kind "openai"`, "do not declare"},
		},
		{
			"a profile's row outside its proxy string's kind",
			`{"kinds": [{"name": "anthropic", "hosts": ["api.anthropic.com"], "ways": ["mint"], "allow": [{"method": "GET", "pathPrefix": "/v1/organizations/"}]}],
			  "profiles": [{"name": "ANTHROPIC_ADMIN", "proxy": "anthropic", "allow": [{"method": "POST", "pathPrefix": "/v1/organizations/"}]}]}`,
			[]string{`profile "ANTHROPIC_ADMIN": profile-allow-outside-kind: allow rows POST /v1/organizations/ are outside the kind anthropic's allow`},
		},
		{
			"a repeated name",
			`{"profiles": [{"name": "GITHUB_ADMIN_PAT"}, {"name": "GITHUB_ADMIN_PAT", "tier": "agent"}]}`,
			[]string{`profiles[1] "GITHUB_ADMIN_PAT"`, "repeats"},
		},
		{
			"workflows at read",
			`{"profiles": [{"name": "GITHUB_WRITE", "github": {"accounts": ["example-org"], "permissions": {"workflows": "read"}}}]}`,
			[]string{`profiles[0] "GITHUB_WRITE"`, "github.permissions.workflows", "write alone"},
		},
		{
			"a github block that names no metadata",
			`{"profiles": [{"name": "GITHUB_READ", "github": {"accounts": ["example-org"], "permissions": {"contents": "read"}}}]}`,
			[]string{`profiles[0] "GITHUB_READ"`, "github.permissions", "names no metadata", "every installation token"},
		},
		{
			"requesters present and empty",
			`{"profiles": [{"name": "GITHUB_ADMIN_PAT", "requesters": []}]}`,
			[]string{`profiles[0] "GITHUB_ADMIN_PAT"`, "requesters", "nobody"},
		},
		{
			"a file that is not JSON",
			"{\"profiles\": [\n  {\"name\": \"GITHUB_ADMIN_PAT\", \"proxy\": {\"hosts\": [\"api.github.com\"]}},\n]}",
			[]string{"not JSON", "invalid character ','", "byte offset 86", "line 2", "column 71"},
		},
		{
			"a field the broker does not know",
			`{"profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "allowed": ["GET"]}}]}`,
			[]string{"unknown field", "allowed", "byte offset 83, line 1, column 83"},
		},
		{
			"today's rules file",
			`{"secrets": [{"name": "GITHUB_ADMIN_PAT", "hosts": ["api.github.com"]}]}`,
			[]string{`unknown field "secrets"`},
		},
		{
			"a profile name in lower case",
			`{"profiles": [{"name": "GITHUB_ADMIN_PAT"}, {"name": "legion_slack_bot_token"}]}`,
			[]string{`profiles[1] "legion_slack_bot_token"`, "not an agent secret name", "no caller can ask for it"},
		},
		{
			"a profile name written with hyphens",
			`{"profiles": [{"name": "LEGION-SLACK-BOT-TOKEN"}]}`,
			[]string{`profiles[0] "LEGION-SLACK-BOT-TOKEN"`, "not an agent secret name", "no caller can ask for it"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := profilesFile(t, c.body)
			code, stdout, stderr := runCheck(t, path)
			if code != 1 {
				t.Fatalf("%s = exit %d, want 1", c.name, code)
			}
			if stdout != "" {
				t.Fatalf("a refused file still printed a report: %q", stdout)
			}
			if lines := strings.Count(strings.TrimRight(stderr, "\n"), "\n") + 1; lines != 1 {
				t.Fatalf("the refusal is %d lines, want one: %q", lines, stderr)
			}
			if !strings.Contains(stderr, path) {
				t.Fatalf("the refusal does not name the file %s: %q", path, stderr)
			}
			text := strings.ReplaceAll(stderr, path, "")
			for _, want := range c.want {
				if !strings.Contains(text, want) {
					t.Fatalf("the refusal does not say %q: %q", want, stderr)
				}
			}
		})
	}
}

type ruleHostRow struct {
	name   string
	host   string
	want   []string
	absent string
}

var ruleHostRows = []ruleHostRow{
	{"a host name in mixed case with a trailing dot", "API.GitHub.com.", []string{"ends in a dot", "write it as api.github.com", "sni mismatch"}, "GitHub"},
	{"an IPv6 address in upper case", "2001:DB8:8::1",
		[]string{"is an IP address", "2001:db8:8::1 in its canonical form", "no TLS server name", "sni mismatch", "name the service by its host name"}, "DB8"},
	{"a scheme with one slash", "https:/slack.com", []string{"is no DNS name"}, "https:"},
	{"a host with a scheme", "https://slack.com", []string{"holds a scheme", "write the service's host name with no scheme"}, "https"},
	{"a Unicode internationalized name", "bücher.example", []string{"punycode", "write it as xn--bcher-kva.example"}, "bücher"},
	{"a trailing dot and a newline", "api.github.com.\n", []string{"white space", "binds nothing"}, "github"},
}

var foldedRuleHosts = []string{"API.GitHub.com", "*.GoogleAPIs.com", "XN--BCHER-KVA.example"}

const hostsKind = "service"

func profilesWithHosts(t *testing.T, name string, hosts ...string) string {
	t.Helper()
	type kind struct {
		Name  string   `json:"name"`
		Hosts []string `json:"hosts"`
		Ways  []string `json:"ways"`
	}
	type profile struct {
		Name  string `json:"name"`
		Proxy string `json:"proxy"`
	}
	body, err := json.Marshal(struct {
		Kinds    []kind    `json:"kinds"`
		Profiles []profile `json:"profiles"`
	}{[]kind{{hostsKind, hosts, []string{proxyrules.WaySwap}}}, []profile{{name, hostsKind}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestProfilesCheckRefusesAHostTheProxyNeverCompares(t *testing.T) {
	t.Parallel()
	for _, c := range ruleHostRows {
		t.Run(c.name, func(t *testing.T) {
			path := profilesFile(t, profilesWithHosts(t, "GITHUB_ADMIN_PAT", "api.github.com", c.host))
			code, stdout, stderr := runCheck(t, path)
			if code != 1 || stdout != "" {
				t.Fatalf("%s = exit %d with stdout %q, want exit 1 and no report", c.name, code, stdout)
			}
			text := strings.ReplaceAll(stderr, path, "")
			for _, want := range append([]string{`kinds[0] "` + hostsKind + `"`, "hosts[1]"}, c.want...) {
				if !strings.Contains(text, want) {
					t.Fatalf("the refusal does not say %q: %q", want, stderr)
				}
			}
			if c.absent != "" && strings.Contains(text, c.absent) {
				t.Fatalf("the refusal holds %q, which it must not: %q", c.absent, stderr)
			}
		})
	}
	t.Run("the control: hosts the grammar serves, in a case a reader could fold", func(t *testing.T) {
		path := profilesFile(t, profilesWithHosts(t, "GITHUB_ADMIN_PAT", foldedRuleHosts...))
		if code, _, stderr := runCheck(t, path); code != 0 || stderr != "" {
			t.Fatalf("a file of hosts in the grammar's spelling = exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
		}
	})
}

func resultsProfileOf(name, hosts, headers, allow, kind string) string {
	fields := []string{`"hosts": [` + hosts + `]`}
	if headers != "" {
		fields = append(fields, `"headers": `+headers)
	}
	if allow != "" {
		fields = append(fields, `"allow": `+allow)
	}
	if kind != "" {
		fields = append(fields, `"kind": "`+kind+`"`)
	}
	return `{"name": "` + name + `", "proxy": {` + strings.Join(fields, ", ") + `}}`
}

func TestProfilesCheckRefusesWhatTheBootRefusesOfTheResultsProfile(t *testing.T) {
	t.Parallel()
	const (
		name     = "DISPATCH_RESULTS_TOKEN"
		headers  = `["Authorization"]`
		allow    = `[{"method": "POST", "pathPrefix": "/api/v1/projects/"}]`
		upstream = resultsBoundHost + "=http://10.0.0.5:8766"
		notSeen  = "profiles check: DISPATCH_RESULTS_TOKEN binds " + resultsBoundHost + "; its tie to BROKER_PROXY_PRIVATE_UPSTREAM was not checked (no --private-upstream)"
		unnamed  = "which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names"
	)
	bound := `"` + resultsBoundHost + `"`
	file := func(profiles ...string) string { return `{"profiles": [` + strings.Join(profiles, ", ") + `]}` }
	right := resultsProfileOf(name, bound, headers, allow, "dpop")

	refused := func(t *testing.T, body string, args []string, wants, faults []string) {
		t.Helper()
		path := profilesFile(t, body)
		code, stdout, stderr := runCheck(t, append([]string{path}, args...)...)
		if code != 1 {
			t.Fatalf("exit %d, want 1: the boot refuses this file", code)
		}
		if stdout != "" {
			t.Fatalf("a refused file still printed a report: %q", stdout)
		}
		if lines := strings.Count(strings.TrimRight(stderr, "\n"), "\n") + 1; lines != 1 {
			t.Fatalf("the refusal is %d lines, want one: %q", lines, stderr)
		}
		if !strings.Contains(stderr, path) {
			t.Fatalf("the refusal does not name the file %s: %q", path, stderr)
		}
		text := strings.ReplaceAll(stderr, path, "")
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Fatalf("the refusal does not say %q: %q", want, stderr)
			}
		}
		if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(text, fault) }) {
			t.Fatalf("the refusal names none of the faults %q: %q", faults, stderr)
		}
		for _, unset := range []string{"BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_AIRLOCK_RULES_FILE"} {
			if strings.Contains(text, unset) {
				t.Fatalf("the refusal names %s, which this run was not given: %q", unset, stderr)
			}
		}
	}

	for _, c := range []struct {
		name   string
		body   string
		wants  []string
		faults []string
	}{
		{"a *. host", file(resultsProfileOf(name, `"*.ci-results.test"`, headers, allow, "dpop")), []string{name, `"*.ci-results.test"`}, []string{"must bind one exact host"}},
		{"two hosts", file(resultsProfileOf(name, bound+`, "`+otherResultsHost+`"`, headers, allow, "dpop")), []string{name, otherResultsHost}, []string{"must bind one exact host"}},
		{"no kind", file(resultsProfileOf(name, bound, headers, allow, "")), []string{name}, []string{"must be a proxy block of kind dpop"}},
		{"kind aws", file(resultsProfileOf(name, bound, headers, allow, "aws")), []string{name}, []string{"must be a proxy block of kind dpop"}},
		{"no allow list", file(resultsProfileOf(name, bound, headers, "", "dpop")), []string{name}, []string{"non-empty allow list"}},
		{"an empty allow list", file(resultsProfileOf(name, bound, headers, "[]", "dpop")), []string{name}, []string{"non-empty allow list"}},
		{"the header X-Token", file(resultsProfileOf(name, bound, `["X-Token"]`, allow, "dpop")), []string{name, "X-Token"}, []string{"Authorization header alone"}},
		{"a kind's *. host over the results host", `{"kinds": [{"name": "wildcard", "hosts": ["*.ci-results.test"], "ways": ["swap"]}], "profiles": [` + right + `]}`, []string{name, "wildcard"}, []string{"binds " + resultsBoundHost + ", the host of the profile " + name}},
		{"dispatch_results_token of kind dpop", file(resultsProfileOf("dispatch_results_token", bound, headers, allow, "dpop")), []string{`dispatch_results_token`}, []string{"not an agent secret name", "dispatch_results_token of kind dpop"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Run("without --private-upstream", func(t *testing.T) { refused(t, c.body, nil, c.wants, c.faults) })
			t.Run("with --private-upstream", func(t *testing.T) {
				refused(t, c.body, []string{"--private-upstream", upstream}, c.wants, c.faults)
			})
		})
	}

	t.Run("--private-upstream: the profile of another host than the destination's", func(t *testing.T) {
		refused(t, file(resultsProfileOf(name, `"`+otherResultsHost+`"`, headers, allow, "dpop")), []string{"--private-upstream", upstream},
			[]string{name, "binds " + otherResultsHost}, []string{unnamed})
	})
	t.Run("--private-upstream: a second dpop profile of a host no destination names", func(t *testing.T) {
		refused(t, file(right, resultsProfileOf("OTHER_TOKEN", `"`+otherResultsHost+`"`, headers, allow, "dpop")), []string{"--private-upstream", upstream},
			[]string{"OTHER_TOKEN", "binds " + otherResultsHost}, []string{unnamed})
	})
	t.Run("--private-upstream: a file with no results profile", func(t *testing.T) {
		refused(t, twoProfiles, []string{"--private-upstream", upstream}, []string{"names the host " + resultsBoundHost}, []string{"no profile of BROKER_PROFILES_FILE of kind dpop binds it"})
	})

	valid := func(t *testing.T, body string, args ...string) string {
		t.Helper()
		path := profilesFile(t, body)
		code, stdout, stderr := runCheck(t, append([]string{path}, args...)...)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
		}
		if !strings.Contains(stdout, path+" is valid") {
			t.Fatalf("the report does not say the file is valid: %q", stdout)
		}
		return stdout
	}
	t.Run("--private-upstream: the right profile, with no not-checked line", func(t *testing.T) {
		if stdout := valid(t, file(right), "--private-upstream", upstream); strings.Contains(stdout, "was not checked") {
			t.Fatalf("a run given the destination says the tie was not checked: %q", stdout)
		}
	})
	t.Run("without --private-upstream: the right profile, with the not-checked line", func(t *testing.T) {
		if stdout := valid(t, file(right)); strings.Count(stdout, notSeen+"\n") != 1 {
			t.Fatalf("the report does not say once, on a line of its own, %q: %q", notSeen, stdout)
		}
	})
	t.Run("--private-upstream given empty: the right profile, with the not-checked line", func(t *testing.T) {
		if stdout := valid(t, file(right), "--private-upstream", ""); strings.Count(stdout, notSeen+"\n") != 1 {
			t.Fatalf("a --private-upstream given empty is not given, so the report says once, on a line of its own, %q: %q", notSeen, stdout)
		}
	})
	t.Run("without --private-upstream: a second dpop profile, with a not-checked line of each", func(t *testing.T) {
		stdout := valid(t, file(right, resultsProfileOf("OTHER_TOKEN", `"`+otherResultsHost+`"`, headers, allow, "dpop")))
		if strings.Count(stdout, notSeen+"\n") != 1 || strings.Count(stdout, "OTHER_TOKEN binds "+otherResultsHost+"; its tie to BROKER_PROXY_PRIVATE_UPSTREAM was not checked") != 1 {
			t.Fatalf("the report does not say once of each dpop block that its tie was not checked: %q", stdout)
		}
	})
	t.Run("without --private-upstream: a file with no results profile, with no not-checked line", func(t *testing.T) {
		if stdout := valid(t, `{"profiles": []}`); strings.Contains(stdout, "was not checked") {
			t.Fatalf("a file with no results profile says a tie was not checked: %q", stdout)
		}
	})
	t.Run("a destination the setting's parser refuses", func(t *testing.T) {
		const word = "secret-word"
		code, stdout, stderr := runCheck(t, profilesFile(t, file(right)), "--private-upstream", resultsBoundHost+"="+userinfoURL("http", "u", word, "10.0.0.5:8766"))
		if code != 2 || stdout != "" {
			t.Fatalf("exit %d with stdout %q, want exit 2 and no report", code, stdout)
		}
		for _, want := range []string{"--private-upstream", "BROKER_PROXY_PRIVATE_UPSTREAM", "carries a user", profilesCheckUsage} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("the usage error does not say %q: %q", want, stderr)
			}
		}
		if strings.Contains(stderr, word) {
			t.Fatalf("the usage error quotes a part of the URL a credential can sit in: %q", stderr)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckHoldsTheDestinationsAddressToTheBootsRule(t *testing.T) {
	t.Parallel()
	path := profilesFile(t, `{"profiles": [`+resultsProfileOf("DISPATCH_RESULTS_TOKEN", `"`+resultsBoundHost+`"`, `["Authorization"]`, `[{"method": "POST", "pathPrefix": "/api/v1/projects/"}]`, "dpop")+`]}`)
	const (
		notJudged    = "it was not judged against the cluster ranges (no --cluster-ranges)"
		serviceRange = "34.118.224.0/20"
		everything   = "0.0.0.0/0, ::/0"
	)
	addressRefused := func(t *testing.T, code int, stdout, stderr string, wants ...string) {
		t.Helper()
		if code != 2 || stdout != "" {
			t.Fatalf("exit %d with stdout %q; want exit 2 and no report, as the boot refuses the destination at start", code, stdout)
		}
		lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n")
		if len(lines) != 2 || lines[1] != profilesCheckUsage {
			t.Fatalf("the refusal reads %q; want one line of the refusal and then the usage line", stderr)
		}
		for _, want := range wants {
			if !strings.Contains(lines[0], want) {
				t.Fatalf("the refusal reads %q; want it to say %q", lines[0], want)
			}
		}
	}
	rangesRuns := []struct {
		name string
		args []string
	}{
		{"no --cluster-ranges", nil},
		{"--cluster-ranges empty", []string{"--cluster-ranges", ""}},
		{"--cluster-ranges " + serviceRange, []string{"--cluster-ranges", serviceRange}},
		{"--cluster-ranges " + everything, []string{"--cluster-ranges", everything}},
	}
	for _, row := range []struct{ url, rule string }{
		{"http://127.0.0.1:8766", "a loopback or link-local address"},
		{"http://[::1]:8766", "a loopback or link-local address"},
		{"http://localhost:8766", "which resolves to loopback"},
		{"http://localhost.:8766", "which resolves to loopback"},
		{"http://169.254.169.254", "a loopback or link-local address"},
		{"http://[fd20:ce::254]", "a cloud metadata server's address"},
		{"http://255.255.255.255:8766", "the IPv4 broadcast address"},
		{"http://0.0.0.0:8766", "an unspecified or multicast address"},
		{"http://0.0.0.1:8766", "an address of 0.0.0.0/8"},
		{"http://[64:ff9b::a9fe:a9fe]", "carries an IPv4 address"},
	} {
		for _, ranges := range rangesRuns {
			t.Run("refused "+row.url+", "+ranges.name, func(t *testing.T) {
				code, stdout, stderr := runCheck(t, append([]string{path, "--private-upstream", resultsBoundHost + "=" + row.url}, ranges.args...)...)
				addressRefused(t, code, stdout, stderr, "--private-upstream", "BROKER_PROXY_PRIVATE_UPSTREAM", row.rule)
			})
		}
	}
	for _, row := range []struct {
		url                     string
		outside, inServiceRange bool
	}{
		{"http://8.8.8.8:8766", true, false},
		{"http://203.0.113.5:8766", true, false},
		{"http://[2001:4860:4860::8888]:8766", true, false},
		{"http://34.118.224.10:8766", true, true},
		{"http://10.0.0.5:8766", false, false},
		{"http://100.64.1.1:8766", false, false},
		{"http://[fd12:3456::5]:8766", false, false},
		{"http://dispatch.dispatch.svc.cluster.local:8766", false, false},
	} {
		for _, ranges := range rangesRuns {
			held := ranges.args == nil || !row.outside || ranges.args[1] == everything || ranges.args[1] == serviceRange && row.inServiceRange
			t.Run(row.url+", "+ranges.name, func(t *testing.T) {
				code, stdout, stderr := runCheck(t, append([]string{path, "--private-upstream", resultsBoundHost + "=" + row.url}, ranges.args...)...)
				if !held {
					addressRefused(t, code, stdout, stderr, "BROKER_PROXY_PRIVATE_UPSTREAM", "outside the private ranges and BROKER_AIRLOCK_CLUSTER_RANGES")
					return
				}
				if code != 0 {
					t.Fatalf("exit %d (%q); want 0", code, stderr)
				}
				switch said := strings.Count(stdout, notJudged+"\n"); {
				case (ranges.args != nil || !row.outside) && said != 0:
					t.Fatalf("the report says the address was not judged against the ranges: %q", stdout)
				case ranges.args == nil && row.outside && said != 1:
					t.Fatalf("the report does not say once, on a line of its own, that the address was not judged against the ranges: %q", stdout)
				}
			})
		}
	}
	for _, run := range []struct {
		name  string
		args  []string
		wants []string
	}{
		{"--cluster-ranges without --private-upstream", []string{"--cluster-ranges", serviceRange}, []string{"--cluster-ranges judges the address of each destination --private-upstream gives, and was given without one"}},
		{"--cluster-ranges not a prefix", []string{"--private-upstream", resultsBoundHost + "=http://10.0.0.5:8766", "--cluster-ranges", serviceRange + ", not-a-prefix"}, []string{"--cluster-ranges: BROKER_AIRLOCK_CLUSTER_RANGES: element 2 is not a CIDR prefix"}},
		{"--cluster-ranges an IPv4-mapped prefix", []string{"--private-upstream", resultsBoundHost + "=http://10.0.0.5:8766", "--cluster-ranges", "::ffff:34.118.224.0/116"}, []string{"element 1 is an IPv4-mapped IPv6 prefix"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			code, stdout, stderr := runCheck(t, append([]string{path}, run.args...)...)
			if code != 2 || stdout != "" {
				t.Fatalf("exit %d with stdout %q; want exit 2 and no report", code, stdout)
			}
			for _, want := range append(run.wants, profilesCheckUsage) {
				if !strings.Contains(stderr, want) {
					t.Fatalf("the usage error does not say %q: %q", want, stderr)
				}
			}
			if strings.Contains(stderr, "not-a-prefix") {
				t.Fatalf("the usage error quotes the element: %q", stderr)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckReportsWhatChangedAgainstTheOldFile(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"kinds": [{"name": "github", "hosts": ["api.github.com"], "ways": ["swap"], "allow": [{"method": "GET", "pathPrefix": "/v1/"}]}],
 "profiles": [
  {"name": "GITHUB_READ", "source": "LEGION_IMPLEMENT_APP", "github": {"accounts": ["example-org"], "permissions": {"contents": "read", "metadata": "read"}}, "proxy": "github"},
  {"name": "LEGACY", "proxy": {"hosts": ["old.example.com"]}}
]}`)
	now := profilesFile(t, `{"generation": 1, "kinds": [{"name": "github", "hosts": ["api.github.com", "uploads.github.com"], "headers": ["authorization", "x-api-key"], "variables": ["GH_TOKEN"],
   "ways": ["swap", "mint"], "allow": [{"method": "POST", "pathPrefix": "/v1/"}], "placeholder_prefix": "tml-", "max_grant": "12h"}],
 "profiles": [
  {"name": "GITHUB_READ", "source": "LEGION_IMPLEMENT_APP", "tier": "agent", "requesters": ["legion-daemon"], "maxGrant": "1h",
   "github": {"accounts": ["example-org", "ada"], "repositories": ["ada/proofs", "example-org/legion"], "permissions": {"contents": "read", "metadata": "read", "pull_requests": "read"}, "value": "token"},
   "proxy": "github", "allow": [{"method": "POST", "pathPrefix": "/v1/repos/", "host": "uploads.github.com"}]}
]}`)
	code, stdout, stderr := runCheck(t, now, "--against", old)
	wantErr := "profiles check: " + now + ": UNKNOWN: not read (no --secrets-json): the allow or hosts of 1 name against " + old +
		", and the names behind 1 kind by their own proxy tag, compared as their kind alone; nothing it read is refused\n"
	if code != exitUnknown || stderr != wantErr {
		t.Fatalf("a valid file against an old one = exit %d with stderr %q, want exit %d and %q", code, stderr, exitUnknown, wantErr)
	}
	want := fmt.Sprintf(`profiles check: %[1]s is valid: 1 profile and 1 kind
profiles check: compared against %[2]s
kind "github": hosts uploads.github.com added
kind "github": headers x-api-key added
kind "github": variables GH_TOKEN added
kind "github": ways mint added
kind "github": allow GET /v1/ removed
kind "github": allow POST /v1/ added
kind "github": placeholder_prefix the default, agent-secrets-placeholder- → tml-
kind "github": max_grant none → 12h
profile "GITHUB_READ": tier the source's → agent
profile "GITHUB_READ": requesters the source's → legion-daemon
profile "GITHUB_READ": maxGrant the source's → 1h0m0s
profile "GITHUB_READ": allow none → POST /v1/repos/ on uploads.github.com
profile "GITHUB_READ": github.accounts ada added
profile "GITHUB_READ": github.repositories every repository the installation reaches → ada/proofs example-org/legion
profile "GITHUB_READ": github.permissions pull_requests read added
profile "GITHUB_READ": github.value installations → token
profile "LEGACY": removed
profile "LEGACY": source LEGACY
profile "LEGACY": loginAlias no
profile "LEGACY": tier the source's
profile "LEGACY": requesters the source's
profile "LEGACY": maxGrant the source's
profile "LEGACY": proxy none
profile "LEGACY": allow none
profile "LEGACY": github none
profile "LEGACY": google none
profile "LEGACY": proxy.hosts old.example.com
profile "LEGACY": proxy.headers authorization
profile "LEGACY": proxy.allow any method and path
profile "LEGACY": proxy.kind ""
widens "GITHUB_READ": POST /v1/repos/ on uploads.github.com
widens "LEGACY": not compared: under %[1]s no profile holds the name, and its stored secret is behind a kind only by its own proxy tag, which only --secrets-json reads
widens kind "github": POST /v1/
hosts "GITHUB_READ": uploads.github.com added
hosts kind "github": uploads.github.com added
profiles check: the kinds both files declare were compared on their own (1 kind): a stored secret behind one by its own proxy tag, which only --secrets-json reads, takes that kind's allow and hosts, and none was named
`, now, old)
	if stdout := withoutOrderLines(stdout); stdout != want {
		t.Fatalf("the report is\n%s\nwant\n%s", stdout, want)
	}
}

func TestProfilesCheckReportsABlockAddedAndABlockRemoved(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"profiles": [{"name": "LEGION_IMPLEMENT_APP", "github": {"accounts": ["example-org"], "permissions": {"contents": "read", "metadata": "read"}}}]}`)
	now := profilesFile(t, `{"generation": 1, "profiles": [{"name": "LEGION_IMPLEMENT_APP", "proxy": {"hosts": ["dispatch.test"], "headers": ["Authorization"], "allow": [{"method": "POST", "pathPrefix": "/api/v1/"}], "kind": "dpop"}}]}`)
	code, stdout, stderr := runCheck(t, now, "--against", old)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
	}
	for _, want := range []string{
		`profile "LEGION_IMPLEMENT_APP": github removed`,
		`profile "LEGION_IMPLEMENT_APP": github.accounts example-org`,
		`profile "LEGION_IMPLEMENT_APP": github.repositories every repository the installation reaches`,
		`profile "LEGION_IMPLEMENT_APP": github.permissions contents read`,
		`profile "LEGION_IMPLEMENT_APP": github.permissions metadata read`,
		`profile "LEGION_IMPLEMENT_APP": github.value installations`,
		`profile "LEGION_IMPLEMENT_APP": proxy block added`,
		`profile "LEGION_IMPLEMENT_APP": proxy.hosts dispatch.test`,
		`profile "LEGION_IMPLEMENT_APP": proxy.headers Authorization`,
		`profile "LEGION_IMPLEMENT_APP": proxy.allow POST /api/v1/`,
		`profile "LEGION_IMPLEMENT_APP": proxy.kind dpop`,
	} {
		if !slices.Contains(strings.Split(stdout, "\n"), want) {
			t.Fatalf("the report does not say %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "google") {
		t.Fatalf("the report names a google block neither file has:\n%s", stdout)
	}
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckReportsAHostRemovedAndAHeaderRemoved(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"kinds": [{"name": "github", "hosts": ["api.github.com", "github.com"], "ways": ["swap"]}], "profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": "github"}]}`)
	now := profilesFile(t, `{"generation": 1, "kinds": [{"name": "github", "hosts": ["api.github.com"], "headers": [], "ways": ["swap"]}], "profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": "github"}]}`)
	code, stdout, stderr := runCheck(t, now, "--against", old)
	if code != exitUnknown || !strings.Contains(stderr, "the names behind 1 kind by their own proxy tag") {
		t.Fatalf("exit %d with stderr %q, want exit %d naming the one kind compared on its own", code, stderr, exitUnknown)
	}
	if got := slices.Concat(linesWith(stdout, "widens kind "), linesWith(stdout, "hosts kind ")); got != nil || !strings.Contains(stdout, "widens: none among what was compared\n") {
		t.Fatalf("a kind that only loses a host and a header lists %q under widens, want nothing:\n%s", got, stdout)
	}
	for _, want := range []string{
		`kind "github": hosts github.com removed`,
		`kind "github": headers authorization removed`,
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("the report does not say %q:\n%s", want, stdout)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckReportsTheDefaultHeaderTheSwapApplies(t *testing.T) {
	t.Parallel()
	names := proxyrules.Kind{}.HeaderNames()
	if len(names) != 1 {
		t.Fatalf("a kind with no headers field names %v; this report reads it as one header", names)
	}
	added := profilesFile(t, `{"kinds": [{"name": "github", "hosts": ["api.github.com"], "ways": ["swap"]}], "profiles": []}`)
	code, stdout, stderr := runCheck(t, added)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
	}
	if want := fmt.Sprintf("kind %q: headers %s\n", "github", names[0]); !strings.Contains(stdout, want) {
		t.Fatalf("the report does not say %q:\n%s", want, stdout)
	}
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckSaysWhenNothingChanged(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"profiles": [{"name": "GITHUB_READ", "github": {"accounts": ["Example-Org"], "permissions": {"contents": "read", "metadata": "read"}}}]}`)
	now := profilesFile(t, `{"generation": 1, "profiles": [{"name": "GITHUB_READ", "github": {"accounts": ["example-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "installations"}}]}`)
	code, stdout, stderr := runCheck(t, now, "--against", old)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
	}
	if !strings.HasSuffix(stdout, "profiles check: nothing changed\nwidens: none\n") {
		t.Fatalf("an unchanged file's report does not end in the nothing-changed line and an empty widens list:\n%s", stdout)
	}
	if strings.Contains(stdout, "profile \"") {
		t.Fatalf("an unchanged file's report names a profile:\n%s", stdout)
	}
}

func TestProfilesCheckRefusesAnOldFileItCannotRead(t *testing.T) {
	t.Parallel()
	now := profilesFile(t, twoProfiles)
	missing := filepath.Join(t.TempDir(), "gone.json")
	code, stdout, stderr := runCheck(t, now, "--against", missing)
	if code != 1 {
		t.Fatalf("--against a file that is not there = exit %d, want 1", code)
	}
	if stdout != "" {
		t.Fatalf("it printed a report anyway: %q", stdout)
	}
	if !strings.Contains(stderr, missing) {
		t.Fatalf("the refusal does not name %s: %q", missing, stderr)
	}
}

func TestProfilesCheckComparesAgainstAnOldFileTheBrokerWouldRefuse(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": {"hosts": ["api.github.com"], "judge": 1800, "guidance": "grant it for the release job"}}]}`)
	now := profilesFile(t, `{"generation": 1, "kinds": [{"name": "github", "hosts": ["api.github.com", "github.com"], "ways": ["swap"]}], "profiles": [{"name": "GITHUB_ADMIN_PAT", "proxy": "github"}]}`)
	code, stdout, stderr := runCheck(t, now, "--against", old)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr", code, stderr)
	}
	lines := strings.Split(stdout, "\n")
	for _, want := range []string{
		`profile "GITHUB_ADMIN_PAT": proxy none → github`,
		`profile "GITHUB_ADMIN_PAT": proxy block removed`,
		`profile "GITHUB_ADMIN_PAT": proxy.hosts api.github.com`,
		"widens: none",
		`hosts "GITHUB_ADMIN_PAT": github.com added`,
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the report does not say %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "judge") || strings.Contains(stdout, "guidance") {
		t.Fatalf("the report names the old block's judge or guidance:\n%s", stdout)
	}
	for _, c := range strictProfileRefusals {
		t.Run(c.name, func(t *testing.T) {
			path := profilesFile(t, c.contents)
			code, stdout, stderr := runCheck(t, path, "--against", old)
			if code != 1 || stdout != "" || !strings.Contains(stderr, path+": ") || !strings.Contains(stderr, c.refusal) {
				t.Fatalf("proposed profiles check = exit %d, stdout %q, stderr %q; want exit 1, no report, and a refusal naming %s and %q", code, stdout, stderr, path, c.refusal)
			}
		})
	}
}

func TestProfilesCheckComparesTheKindsAFileDeclares(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"profiles": [{"name": "TOKEN", "proxy": {"hosts": ["api.example.com"]}}]}`)
	for _, kind := range []string{"token", "bearer"} {
		t.Run(kind, func(t *testing.T) {
			now := profilesFile(t, `{"generation": 1, "kinds": [{"name": "`+kind+`", "hosts": ["api.example.com"], "ways": ["swap", "mint"]}], "profiles": [{"name": "TOKEN", "proxy": "`+kind+`"}]}`)
			code, stdout, stderr := runCheck(t, now, "--against", old)
			if code != 0 || stderr != "" {
				t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr:\n%s", code, stderr, stdout)
			}
			lines := strings.Split(stdout, "\n")
			for _, want := range []string{
				fmt.Sprintf("kind %q: added", kind),
				fmt.Sprintf("kind %q: hosts api.example.com", kind),
				fmt.Sprintf(`profile "TOKEN": proxy none → %s`, kind),
				`profile "TOKEN": proxy block removed`,
				"widens: none",
			} {
				if !slices.Contains(lines, want) {
					t.Errorf("the report does not say %q:\n%s", want, stdout)
				}
			}
			if strings.Contains(stdout, "UNKNOWN") || strings.Contains(stdout, "widens kind") {
				t.Errorf("the report compares a kind the old file does not declare:\n%s", stdout)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestProfilesCheckServesNoTagByAKindAFileOfNoKindsMadeForABlock(t *testing.T) {
	t.Parallel()
	old := profilesFile(t, `{"profiles": [{"name": "TOKEN", "proxy": {"hosts": ["api.example.com"]}}, {"name": "OTHER", "source": "OTHER_SRC"}]}`)
	now := profilesFile(t, `{"generation": 1, "kinds": [{"name": "token", "hosts": ["api.example.com"], "ways": ["swap", "mint"]}], "profiles": [{"name": "TOKEN", "proxy": "token"}, {"name": "OTHER", "source": "OTHER_SRC"}]}`)
	tags := writeTempFile(t, "secrets.json", []byte(`[
  {"name": "projects/1/secrets/agent-secrets-token", "annotations": {"owner": "shared", "tier": "agent"}},
  {"name": "projects/1/secrets/agent-secrets-other-src", "annotations": {"owner": "shared", "tier": "agent", "proxy": "token"}}
]`))
	code, stdout, stderr := runCheck(t, now, "--against", old, "--secrets-json", tags)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d with stderr %q, want exit 0 and nothing on stderr:\n%s", code, stderr, stdout)
	}
	if served := linesWith(stdout, "served "); len(served) != 1 || !strings.HasPrefix(served[0], `served "TOKEN": `) {
		t.Errorf("the names behind the proxy under the old file are %q; want TOKEN alone, behind its block", served)
	}
}

func TestProfilesCheckRefusesAUsageError(t *testing.T) {
	t.Parallel()
	path := profilesFile(t, twoProfiles)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"no file", nil},
		{"a blank file name", []string{"  "}},
		{"two files", []string{path, path}},
		{"a second positional after the flag", []string{path, "--against", path, path}},
		{"an unknown flag", []string{"--compare-to", path}},
		{"--secrets-json with no file", []string{path, "--secrets-json"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runCheck(t, c.args...)
			if code != 2 {
				t.Fatalf("%s = exit %d, want 2", c.name, code)
			}
			if stdout != "" {
				t.Fatalf("a usage error printed a report: %q", stdout)
			}
			if !strings.Contains(stderr, profilesCheckUsage) {
				t.Fatalf("a usage error printed no usage line: %q", stderr)
			}
		})
	}
}

func TestTheBinaryRoutesEachSubcommandWord(t *testing.T) {
	t.Parallel()
	binPath := buildBroker(t)
	path := profilesFile(t, twoProfiles)

	out, err := exec.Command(binPath, profilesCommand, profilesCheckCommand, path).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitUnknown {
		t.Fatalf("broker profiles check %s = %v, want exit %d\n%s", path, err, exitUnknown, out)
	}
	t.Logf("broker profiles check %s printed:\n%s", path, out)
	for _, want := range []string{"is valid: 2 profiles and 2 kinds", `kind "openai": hosts api.openai.com`, `UNKNOWN: profile "GITHUB_ADMIN_PAT"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("the binary's report does not say %q: %s", want, out)
		}
	}

	exitsTwo := func(t *testing.T, want []string, args ...string) string {
		t.Helper()
		out, err := exec.Command(binPath, args...).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("broker %s = %v, want exit 2\n%s", strings.Join(args, " "), err, out)
		}
		for _, w := range want {
			if !strings.Contains(string(out), w) {
				t.Fatalf("broker %s does not say %q: %s", strings.Join(args, " "), w, out)
			}
		}
		return string(out)
	}
	exitsTwo(t, []string{profilesCheckUsage}, profilesCommand)
	exitsTwo(t, []string{profilesCheckUsage}, profilesCommand, "validate", path)
	if out := exitsTwo(t, []string{"airlock-check is removed", "broker profiles check <file> [--against <old file>] [--secrets-json <file>]"}, "airlock-check", path); strings.Contains(out, "is valid") {
		t.Fatalf("the removed airlock-check read the file: %s", out)
	}
	exitsTwo(t, []string{"usage: broker " + endSessionsCommand + " <login>"}, endSessionsCommand)
	exitsTwo(t, []string{"usage: broker " + revokeDispatchSignInsCommand + ", with no argument"}, revokeDispatchSignInsCommand, "extra")
}

func userinfoURL(scheme, user, password, rest string) string {
	return scheme + "://" + user + ":" + password + "@" + rest
}

func atGeneration(t *testing.T, profiles string, generation int64) string {
	t.Helper()
	rest, ok := strings.CutPrefix(strings.TrimLeft(profiles, " \t\r\n"), "{")
	if !ok {
		t.Fatalf("the profiles file is not a JSON object: %s", profiles)
	}
	return fmt.Sprintf(`{"generation": %d, `, generation) + rest
}

func withoutOrderLines(report string) string {
	var kept []string
	for _, line := range strings.SplitAfter(report, "\n") {
		if !strings.HasPrefix(line, profilesCheckName+": generation ") && !strings.HasPrefix(line, profilesCheckName+": policy configuration") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "")
}

func generationProfiles(generation, profiles string) string {
	if generation == "" {
		return `{"profiles": ` + profiles + `}`
	}
	return `{"generation": ` + generation + `, "profiles": ` + profiles + `}`
}

const (
	alphaProfile      = `[{"name": "ALPHA_TOKEN"}]`
	alphaBetaProfiles = `[{"name": "ALPHA_TOKEN"}, {"name": "BETA_TOKEN"}]`
)

func profilesCheckRun(t *testing.T, bin, now, old string, args ...string) (int, string, string) {
	t.Helper()
	return runBinary(t, bin, nil, append([]string{profilesCommand, profilesCheckCommand, profilesFile(t, now), "--against", profilesFile(t, old)}, args...)...)
}

func TestProfilesCheckOrdersGenerations(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	descriptor := descriptorFile(t, bin, fixtureSettings)
	configs := []string{"--" + configFlag, descriptor, "--" + againstConfigFlag, descriptor}
	for _, row := range []struct {
		name, old, now string
		code           int
		says           string
	}{
		{"unchanged_equal", generationProfiles("1", alphaProfile), generationProfiles("1", alphaProfile), 0, "profiles check: generation 1, unchanged"},
		{"changed_equal", generationProfiles("1", alphaProfile), generationProfiles("1", alphaBetaProfiles), 1, "the file changed at"},
		{"decrease", generationProfiles("2", alphaProfile), generationProfiles("1", alphaBetaProfiles), 1, "generation 1 is lower than"},
		{"increase", generationProfiles("1", alphaProfile), generationProfiles("2", alphaBetaProfiles), 0, "profiles check: generation 1 → 2"},
		{"rollback_content_higher", generationProfiles("2", alphaBetaProfiles), generationProfiles("3", alphaProfile), 0, "profiles check: generation 2 → 3"},
		{"legacy_absent_to_one", generationProfiles("", alphaProfile), generationProfiles("1", alphaProfile), 0, "profiles check: generation 0 → 1"},
		{"explicit_zero", generationProfiles("", alphaProfile), generationProfiles("0", alphaProfile), 1, "the file changed at"},
		{"maximum", generationProfiles("9223372036854775806", alphaProfile), generationProfiles("9223372036854775807", alphaBetaProfiles), 0, "profiles check: generation 9223372036854775806 → 9223372036854775807"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := profilesCheckRun(t, bin, row.now, row.old, configs...)
			if code != row.code {
				t.Fatalf("%s = exit %d, want %d", row.name, code, row.code)
			}
			if out := map[bool]string{true: stdout, false: stderr}[row.code == 0]; !strings.Contains(out, row.says) {
				t.Fatalf("%s does not say %q", row.name, row.says)
			}
			if row.code == 0 && stderr != "" {
				t.Fatalf("%s passed with %q on stderr", row.name, stderr)
			}
		})
	}
	for _, row := range []struct{ name, value string }{
		{"overflow", "9223372036854775808"}, {"negative", "-1"}, {"string", `"1"`}, {"null", "null"}, {"fraction", "1.5"}, {"exponent", "1e1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			invalid := generationProfiles(row.value, alphaProfile)
			code, stdout, stderr := profilesCheckRun(t, bin, invalid, invalid, configs...)
			if code != 1 || stdout != "" || !strings.Contains(stderr, "generation must be an integer literal from 0 through 9223372036854775807") {
				t.Fatalf("a file whose generation is %s = exit %d, stdout %q; want exit 1 refusing the generation and no report", row.value, code, stdout)
			}
			code, _, stderr = profilesCheckRun(t, bin, generationProfiles("1", alphaProfile), invalid, configs...)
			if code != 1 || !strings.Contains(stderr, "generation must be an integer literal from 0 through 9223372036854775807") {
				t.Fatalf("against a file whose generation is %s = exit %d; want exit 1 refusing its generation", row.value, code)
			}
		})
	}
}

func rewrittenDescriptor(t *testing.T, path string, redigest bool, edit func(members, inputs map[string]json.RawMessage)) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var members, inputs map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(members["inputs"], &inputs); err != nil {
		t.Fatal(err)
	}
	edit(members, inputs)
	if members["inputs"], err = policy.CanonicalJSON(inputs); err != nil {
		t.Fatal(err)
	}
	if redigest {
		_, digest, err := policy.CanonicalDigest(map[string]json.RawMessage{"descriptor_version": members["descriptor_version"], "inputs": members["inputs"]})
		if err != nil {
			t.Fatal(err)
		}
		members["digest"], _ = json.Marshal(digest)
	}
	line, err := policy.CanonicalJSON(members)
	if err != nil {
		t.Fatal(err)
	}
	return writeTempFile(t, "descriptor.json", append(line, '\n'))
}

func TestProfilesCheckComparesConfiguration(t *testing.T) {
	t.Parallel()
	bin := buildBroker(t)
	base := descriptorFile(t, bin, fixtureSettings)
	uppercaseOff := descriptorFile(t, bin, withSettings(map[string]string{"BROKER_UPPERCASE_NAMES": "off"}))
	nextVersion := rewrittenDescriptor(t, base, true, func(members, _ map[string]json.RawMessage) {
		members["descriptor_version"] = json.RawMessage(strconv.Itoa(policy.DescriptorVersion + 1))
	})
	edited := rewrittenDescriptor(t, base, false, func(_, inputs map[string]json.RawMessage) {
		inputs["uppercase_names_off"] = json.RawMessage("true")
	})
	versionOne := rewrittenDescriptor(t, base, true, func(members, inputs map[string]json.RawMessage) {
		members["descriptor_version"] = json.RawMessage("1")
		delete(inputs, "azure_login_secret")
		delete(inputs, mintSourcesMember)
	})
	versionOneEdited := rewrittenDescriptor(t, versionOne, false, func(_, inputs map[string]json.RawMessage) {
		inputs["uppercase_names_off"] = json.RawMessage("true")
	})
	versionOneWithAzure := rewrittenDescriptor(t, base, true, func(members, _ map[string]json.RawMessage) {
		members["descriptor_version"] = json.RawMessage("1")
	})
	equal, greater := generationProfiles("1", alphaProfile), generationProfiles("2", alphaBetaProfiles)
	newer := fmt.Sprintf("descriptor_version %d is newer than", policy.DescriptorVersion+1)
	configArg, againstConfigArg := "--"+configFlag, "--"+againstConfigFlag
	for _, row := range []struct {
		name     string
		now      string
		args     []string
		code     int
		says     []string
		stderrOK bool
	}{
		{"an equal generation, file and configuration", equal, []string{configArg, base, againstConfigArg, base}, 0, []string{"profiles check: policy configuration unchanged: "}, false},
		{"one input changed at an equal generation", equal, []string{configArg, uppercaseOff, againstConfigArg, base}, 1, []string{"the policy configuration changed at", "uppercase_names_off false → true"}, true},
		{"a changed descriptor version at an equal generation", equal, []string{configArg, nextVersion, againstConfigArg, base}, 1, []string{newer}, true},
		{"one input changed at a greater generation", greater, []string{configArg, uppercaseOff, againstConfigArg, base}, 0, []string{"profiles check: policy configuration: uppercase_names_off false → true"}, false},
		{"inputs edited after the digest", equal, []string{configArg, edited, againstConfigArg, base}, 1, []string{"is not the digest of its descriptor_version and inputs"}, true},
		{"a newer descriptor version at a greater generation", greater, []string{configArg, nextVersion, againstConfigArg, base}, 1, []string{newer}, true},
		{"version 1 on both sides at an equal generation", equal, []string{configArg, versionOne, againstConfigArg, versionOne}, 0, []string{"profiles check: policy configuration unchanged: "}, false},
		{"version 1 against this version at an equal generation", equal, []string{configArg, base, againstConfigArg, versionOne}, 1, []string{"the policy configuration changed at", fmt.Sprintf("descriptor_version 1 → %d", policy.DescriptorVersion), `azure_login_secret absent → ""`, mintSourcesMember + " absent → {}"}, true},
		{"version 1 against this version at a greater generation", greater, []string{configArg, base, againstConfigArg, versionOne}, 0, []string{fmt.Sprintf("profiles check: policy configuration: descriptor_version 1 → %d", policy.DescriptorVersion), `profiles check: policy configuration: azure_login_secret absent → ""`, "profiles check: policy configuration: " + mintSourcesMember + " absent → {}"}, false},
		{"a version-1 descriptor edited after its digest", greater, []string{configArg, base, againstConfigArg, versionOneEdited}, 1, []string{"is not the digest of its descriptor_version and inputs"}, true},
		{"a version-1 descriptor that holds azure_login_secret", greater, []string{configArg, base, againstConfigArg, versionOneWithAzure}, 1, []string{"is not the canonical inputs of descriptor_version 1"}, true},
		{"--config without --against-config", equal, []string{configArg, base}, 2, []string{profilesCheckUsage}, true},
		{"--against-config without --config", equal, []string{againstConfigArg, base}, 2, []string{profilesCheckUsage}, true},
		{"neither at an equal generation", equal, nil, exitUnknown, []string{"UNKNOWN: the policy configuration was not compared"}, true},
		{"neither at a greater generation", greater, nil, 0, []string{"profiles check: policy configuration not compared (no --config and --against-config)"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := profilesCheckRun(t, bin, row.now, equal, row.args...)
			if code != row.code {
				t.Fatalf("%s = exit %d, want %d", row.name, code, row.code)
			}
			out := stdout
			if row.stderrOK {
				out = stderr
			} else if stderr != "" {
				t.Fatalf("%s wrote %q on stderr", row.name, stderr)
			}
			for _, says := range row.says {
				if !strings.Contains(out, says) {
					t.Errorf("%s does not say %q", row.name, says)
				}
			}
		})
	}
	t.Run("both configuration flags without --against", func(t *testing.T) {
		code, stdout, stderr := runBinary(t, bin, nil, profilesCommand, profilesCheckCommand, profilesFile(t, equal), configArg, base, againstConfigArg, base)
		if code != 2 || stdout != "" || !strings.Contains(stderr, profilesCheckUsage) {
			t.Fatalf("--config and --against-config with no --against = exit %d, stdout %q; want exit 2 and the usage line", code, stdout)
		}
	})
	t.Run("a file checked alone", func(t *testing.T) {
		code, stdout, stderr := runBinary(t, bin, nil, profilesCommand, profilesCheckCommand, profilesFile(t, equal))
		if code != 0 || stderr != "" || strings.Contains(stdout, "UNKNOWN") || strings.Contains(stdout, "policy configuration") {
			t.Fatalf("a file checked alone = exit %d, stdout %q, stderr %q; want exit 0, no UNKNOWN and no configuration line", code, stdout, stderr)
		}
	})
}
