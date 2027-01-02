package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const faultKinds = `[
  {"name": "github", "hosts": ["api.github.com", "github.com"], "ways": ["swap", "mint"]},
  {"name": "slack", "hosts": ["slack.com"], "ways": ["swap"]},
  {"name": "gcp", "hosts": ["*.googleapis.com"], "ways": ["mint"]},
  {"name": "capped", "hosts": ["capped.example.com"], "ways": ["swap"], "max_grant": "1h"},
  {"name": "narrow", "hosts": ["narrow.example.com"], "ways": ["swap"], "allow": [{"method": "GET", "pathPrefix": "/v1/"}]}
]`

const faultOwner = "ada@example.com"

func stored(name string, tags map[string]string) memory.Secret {
	s := policytest.Secret(name, faultOwner, policy.TierAgent, "value")
	maps.Copy(s.Tags, tags)
	return s
}

func app(name string, tags map[string]string) memory.Secret {
	s := policytest.TypeSecret(name, faultOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	maps.Copy(s.Tags, tags)
	return s
}

func dottedApp() memory.Secret {
	return policytest.Proxied(policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent,
		policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github")
}

func deleted(s memory.Secret) memory.Secret {
	at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	s.DeletedAt = &at
	return s
}

func gcloudList(t *testing.T, store []memory.Secret) string {
	t.Helper()
	type entry struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
		ExpireTime  *time.Time        `json:"expireTime,omitempty"`
	}
	list := make([]entry, len(store))
	for i, s := range store {
		list[i] = entry{"projects/1/secrets/agent-secrets-" + strings.TrimPrefix(s.Name, policytest.Prefix), s.Tags, s.DeletedAt}
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "secrets.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type loadRow struct {
	file, against           string
	store                   []memory.Secret
	profile, secret, reason string
	also                    []string
}

func (r loadRow) holds(t *testing.T) {
	t.Helper()
	set := policytest.ProfiledCurrent(t, memory.New(r.store...), r.file).Get()
	var key, subject string
	switch {
	case r.reason == "":
	case r.profile != "":
		key, subject = "profile:"+r.profile, `profile "`+r.profile+`"`
	default:
		key, subject = policytest.ID(r.secret), `secret "`+r.secret+`"`
	}
	refusal, refused := set.Refused[key]
	if r.reason == "" {
		if len(set.Refused) != 0 {
			t.Fatalf("the load refuses the control's secrets: %+v", set.Refused)
		}
	} else if !refused || refusal.Reason != r.reason {
		t.Fatalf("the load refuses %s %+v (refused %t); the row means %s", subject, refusal, refused, r.reason)
	}

	args := []string{profilesFile(t, r.file), "--secrets-json", gcloudList(t, r.store)}
	if r.against != "" {
		args = []string{profilesFile(t, atGeneration(t, r.file, 1)), "--secrets-json", gcloudList(t, r.store), "--against", profilesFile(t, r.against)}
	}
	code, stdout, stderr := runCheck(t, args...)
	if r.reason == "" {
		if code != 0 || stderr != "" {
			t.Fatalf("the check of the control = exit %d, stderr %q; want exit 0, as the load serves each secret", code, stderr)
		}
		return
	}
	if code != 1 || stdout != "" {
		t.Fatalf("the check = exit %d with stdout %q; want exit 1 and no report, as the load refuses %s", code, stdout, subject)
	}
	want := subject + ": " + refusal.Reason + ": " + refusal.Detail + "\n"
	if !strings.Contains(stderr, want) {
		t.Fatalf("the check does not refuse %s with the load's reason and detail: no %q in %q", subject, want, stderr)
	}
	var reasons []string
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if _, rest, ok := strings.Cut(line, ": "+subject+": "); ok {
			reason, _, _ := strings.Cut(rest, ": ")
			reasons = append(reasons, reason)
		}
	}
	wantReasons := append([]string{r.reason}, r.also...)
	if !slices.Equal(reasons, wantReasons) {
		t.Fatalf("the check refuses %s for %q; want %q", subject, reasons, wantReasons)
	}
}

func TestProfilesCheckRefusesWhatTheLoadRefusesOfANameBehindTheProxy(t *testing.T) {
	t.Parallel()
	narrowed := map[string]string{policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}
	const appBlock = `"github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}`
	const googleBlock = `"google": {"scopes": ["devstorage.read_only"]}`
	for _, c := range []struct {
		name                    string
		profiles                []string
		store                   []memory.Secret
		profile, secret, reason string
		also                    []string
	}{
		{
			"a proxy string naming another kind than its source's tag",
			[]string{`{"name": "TOKEN_READ", "source": "TOKEN", "proxy": "github"}`},
			[]memory.Secret{stored("TOKEN", map[string]string{policy.TagProxy: "slack"})},
			"TOKEN_READ", "", policy.ReasonProxyKindConflict, nil,
		},
		{
			"a stored token's profile behind no kind",
			[]string{`{"name": "TOKEN"}`},
			[]memory.Secret{stored("TOKEN", nil)},
			"TOKEN", "", policy.ReasonProfileSourceNotProxied, nil,
		},
		{
			"an allow behind no kind",
			[]string{`{"name": "APP_READ", "source": "APP", ` + appBlock + `, "allow": [{"method": "GET", "pathPrefix": "/repos/"}]}`},
			[]memory.Secret{app("APP", nil)},
			"APP_READ", "", policy.ReasonProfileSourceNotProxied, nil,
		},
		{
			"a stored token behind a kind that only mints",
			[]string{`{"name": "TOKEN", "proxy": "gcp"}`},
			[]memory.Secret{stored("TOKEN", nil)},
			"TOKEN", "", policy.ReasonProxyWay, nil,
		},
		{
			"a GitHub block behind a kind with no mint way",
			[]string{`{"name": "SLACK_BOT", ` + appBlock + `}`},
			[]memory.Secret{policytest.Proxied(policytest.Secret("SLACK_BOT", "alice@example.com", policy.TierAgent, "value"), "slack")},
			"SLACK_BOT", "", policy.ReasonProfileBlockMismatch, []string{policy.ReasonProfileBlockMismatch},
		},
		{
			"a Google block on a Google login source",
			[]string{`{"name": "GOOGLE_LOGIN", ` + googleBlock + `}`},
			[]memory.Secret{policytest.Proxied(policytest.TypeSecret("GOOGLE_LOGIN", "alice@example.com", policy.TierAgent,
				policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), "gcp")},
			"GOOGLE_LOGIN", "", policy.ReasonProfileBlockMismatch, nil,
		},
		{
			"no max-grant under a kind that caps a grant",
			[]string{`{"name": "TOKEN", "proxy": "capped"}`},
			[]memory.Secret{stored("TOKEN", nil)},
			"TOKEN", "", policy.ReasonProxyMaxGrant, nil,
		},
		{
			"a profile's maxGrant above its kind's",
			[]string{`{"name": "TOKEN", "proxy": "capped", "maxGrant": "2h"}`},
			[]memory.Secret{stored("TOKEN", map[string]string{policy.TagMaxGrant: "12h"})},
			"TOKEN", "", policy.ReasonProxyMaxGrant, nil,
		},
		{
			"an allow whose source carries no proxy-narrowed tag",
			[]string{`{"name": "TOKEN", "proxy": "narrow", "allow": [{"method": "GET", "pathPrefix": "/v1/items"}]}`},
			[]memory.Secret{stored("TOKEN", nil)},
			"TOKEN", "", policy.ReasonProfileAllowNotNarrowed, nil,
		},
		{
			"a row on a host its kind does not bind",
			[]string{`{"name": "TOKEN", "proxy": "github", "allow": [{"method": "GET", "pathPrefix": "/x", "host": "slack.com"}]}`},
			[]memory.Secret{stored("TOKEN", narrowed)},
			"TOKEN", "", policy.ReasonProfileAllowHost, nil,
		},
		{
			"a row outside its kind's allow",
			[]string{`{"name": "TOKEN", "proxy": "narrow", "allow": [{"method": "POST", "pathPrefix": "/v1/"}]}`},
			[]memory.Secret{stored("TOKEN", narrowed)},
			"TOKEN", "", policy.ReasonProfileAllowOutsideKind, nil,
		},
		{
			"a proxy tag naming no kind of the file",
			nil,
			[]memory.Secret{stored("LONE", map[string]string{policy.TagProxy: "nokind"})},
			"", "LONE", policy.ReasonProxyKindUnknown, nil,
		},
		{
			"a proxy tag of a kind whose ways do not take the secret's type",
			nil,
			[]memory.Secret{stored("LONE", map[string]string{policy.TagProxy: "gcp"})},
			"", "LONE", policy.ReasonProxyWay, nil,
		},
		{
			"a proxy-narrowed tag that is not true",
			nil,
			[]memory.Secret{stored("LONE", map[string]string{policy.TagProxy: "slack", policy.TagProxyNarrowed: "yes"})},
			"", "LONE", policy.ReasonProxyNarrowedMalformed, nil,
		},
		{
			"a narrowed secret no profile names",
			nil,
			[]memory.Secret{stored("LONE", map[string]string{policy.TagProxy: "slack", policy.TagProxyNarrowed: policy.ProxyNarrowedTrue})},
			"", "LONE", policy.ReasonProxyNarrowedProfiles, nil,
		},
		{
			"a profile whose source the load refuses",
			[]string{`{"name": "TOKEN_READ", "source": "TOKEN", "proxy": "github"}`},
			[]memory.Secret{stored("TOKEN", map[string]string{policy.TagProxy: "nokind"})},
			"TOKEN_READ", "", policy.ReasonProfileSourceMissing, nil,
		},
		{
			"a profile whose source is another profile",
			[]string{`{"name": "TOKEN_READ", "source": "TOKEN", "proxy": "github"}`, `{"name": "READ_OF_READ", "source": "TOKEN_READ", "proxy": "github"}`},
			[]memory.Secret{stored("TOKEN", nil)},
			"READ_OF_READ", "", policy.ReasonProfileSourceMissing, nil,
		},
		{
			"a profile whose source is absent",
			[]string{`{"name": "TOKEN_READ", "source": "GONE", "proxy": "github"}`},
			[]memory.Secret{stored("OTHER", nil)},
			"TOKEN_READ", "", policy.ReasonProfileSourceMissing, nil,
		},
		{
			"a dotted secret's proxy tag naming no kind of the file",
			nil,
			[]memory.Secret{stored("slack.ada", map[string]string{policy.TagProxy: "nokind"})},
			"", "slack.ada", policy.ReasonProxyKindUnknown, nil,
		},
		{
			"a dotted profile's proxy string naming another kind than its dotted source's tag",
			[]string{`{"name": "slack.ada.read", "source": "slack.ada", "proxy": "github"}`},
			[]memory.Secret{stored("slack.ada", map[string]string{policy.TagProxy: "slack"})},
			"slack.ada.read", "", policy.ReasonProxyKindConflict, nil,
		},
		{
			"a dotted profile whose first label is not the kind its source's proxy tag names",
			[]string{`{"name": "slack.legion.x", "source": "github.legion"}`},
			[]memory.Secret{policytest.Proxied(policytest.Secret("github.legion", policy.OwnerShared, policy.TierAgent, "value"), "github")},
			"slack.legion.x", "", policy.ReasonNameKindMismatch, nil,
		},
		{
			"a profile named as one of its dotted App's access words",
			[]string{`{"name": "github.legion.read", "source": "github.legion", ` + appBlock + `}`},
			[]memory.Secret{dottedApp()},
			"github.legion.read", "", policy.ReasonNameIsAccessWord, nil,
		},
		{
			"a profile of a dotted App's own name",
			[]string{`{"name": "github.legion", ` + appBlock + `}`},
			[]memory.Secret{dottedApp()},
			"github.legion", "", policy.ReasonGitHubAppByName, nil,
		},
		{
			"an app value on a github-installations source",
			[]string{`{"name": "INSTALLS_APP", "source": "INSTALLS", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}}`},
			[]memory.Secret{policytest.Proxied(policytest.TypeSecret("INSTALLS", faultOwner, policy.TierAgent,
				policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations)), "github")},
			"INSTALLS_APP", "", policy.ReasonProfileBlockMismatch, nil,
		},
		{
			"the control: a narrowed profile within its kind",
			[]string{`{"name": "TOKEN", "proxy": "narrow", "allow": [{"method": "GET", "pathPrefix": "/v1/items"}]}`},
			[]memory.Secret{stored("TOKEN", narrowed)},
			"TOKEN", "", "", nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := policytest.Declaring(policytest.KindsFileOf(faultKinds, c.profiles...), "legion")
			loadRow{file: file, store: c.store, profile: c.profile, secret: c.secret, reason: c.reason, also: c.also}.holds(t)
		})
	}
}

func TestTheProfilesCheckRefusesWhatTheLoadRefusesOfANameRule(t *testing.T) {
	t.Parallel()
	const appBlock = `"github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}`
	kinds := policytest.KindsFileOf(faultKinds)
	for _, c := range []struct {
		name string
		loadRow
	}{
		{"a stored secret in another person's namespace", loadRow{
			policytest.ProfilesFile(), "",
			[]memory.Secret{policytest.Secret("github.alice", "bob@example.com", policy.TierAgent, "value")},
			"", "github.alice", policy.ReasonNamespaceOwnerMismatch, nil,
		}},
		{"a shared secret in a namespace the file does not declare", loadRow{
			policytest.ProfilesFile(), "",
			[]memory.Secret{policytest.Secret("slack.spend", policy.OwnerShared, policy.TierAgent, "value")},
			"", "slack.spend", policy.ReasonNamespaceUndeclared, nil,
		}},
		{"a stored secret named as an access word of an App that is not stored", loadRow{
			policytest.ProfilesFile(), "",
			[]memory.Secret{policytest.Secret("github.carol.read", "carol@example.com", policy.TierAgent, "value")},
			"", "github.carol.read", policy.ReasonNameIsAccessWord, nil,
		}},
		{"a dotted secret whose first label is not the kind its proxy tag names", loadRow{
			policytest.Declaring(kinds, "legion"), "",
			[]memory.Secret{policytest.Proxied(policytest.Secret("slack.legion", policy.OwnerShared, policy.TierAgent, "value"), "github")},
			"", "slack.legion", policy.ReasonNameKindMismatch, nil,
		}},
		{"a change that removes the namespace a shared secret stands in", loadRow{
			policytest.ProfilesFile(), policytest.Declaring(policytest.ProfilesFile(), "acme"),
			[]memory.Secret{policytest.Secret("typesafe.acme", policy.OwnerShared, policy.TierAgent, "value")},
			"", "typesafe.acme", policy.ReasonNamespaceUndeclared, nil,
		}},
		{"a profile in a namespace its source's owner does not hold", loadRow{
			policytest.ProfilesFile(`{"name": "github.bob.read-all", "source": "github.alice", ` + appBlock + `}`), "",
			[]memory.Secret{policytest.TypeSecret("github.alice", "alice@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))},
			"github.bob.read-all", "", policy.ReasonNamespaceOwnerMismatch, nil,
		}},
		{"a shared secret scheduled for deletion in a namespace the file does not declare", loadRow{
			policytest.ProfilesFile(), policytest.Declaring(policytest.ProfilesFile(), "acme"),
			[]memory.Secret{
				policytest.Secret("github.alice", "alice@example.com", policy.TierAgent, "value"),
				deleted(policytest.Secret("typesafe.acme", policy.OwnerShared, policy.TierAgent, "value")),
			},
			"", "", "", nil,
		}},
		{"the control: each secret in a namespace that fits its owner", loadRow{
			policytest.Declaring(kinds, "acme", "engineering", "legion", "spend"), policytest.Declaring(kinds, "legion"),
			[]memory.Secret{
				policytest.Secret("github.alice", "alice@example.com", policy.TierAgent, "value"),
				policytest.Secret("slack.spend", policy.OwnerShared, policy.TierAgent, "value"),
				policytest.Secret("typesafe.acme", policy.OwnerShared, policy.TierAgent, "value"),
				policytest.Proxied(policytest.Secret("slack.legion", policy.OwnerShared, policy.TierAgent, "value"), "slack"),
				policytest.Secret("group.engineering", "group:engineering@example.com", policy.TierAgent, "value"),
			},
			"", "", "", nil,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.holds(t)
		})
	}
}

func TestProfilesCheckReadsASourceWaitingForItsValueAsServed(t *testing.T) {
	t.Parallel()
	file := policytest.KindsFileOf(faultKinds, `{"name": "TOKEN_READ", "source": "TOKEN", "proxy": "github"}`)
	created := time.Now()
	waiting := stored("TOKEN", map[string]string{secretstore.CreateLabel: "0123456789abcdef0123456789abcdef"})
	waiting.Value, waiting.CreatedAt = "", &created
	for _, c := range []struct {
		name   string
		source memory.Secret
		detail string
	}{
		{"waiting for its value", waiting, "source TOKEN: " + policy.ReasonPendingValue},
		{"the control: with its value", stored("TOKEN", nil), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			set := policytest.ProfiledCurrent(t, memory.New(c.source), file).Get()
			refusal, refused := set.Refused["profile:TOKEN_READ"]
			if refused != (c.detail != "") || refusal.Detail != c.detail {
				t.Fatalf("the load refuses TOKEN_READ %+v (refused %t); want detail %q", refusal, refused, c.detail)
			}
			if code, _, stderr := runCheck(t, profilesFile(t, file), "--secrets-json", gcloudList(t, []memory.Secret{c.source})); code != 0 || stderr != "" {
				t.Fatalf("the check = exit %d, stderr %q; want exit 0, since the list shows no value state", code, stderr)
			}
		})
	}
}
