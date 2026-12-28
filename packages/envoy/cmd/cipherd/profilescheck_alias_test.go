package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// TestProfilesCheckHoldsALoginAliasAsTheLoadDoes: `profiles check --secrets-json` reads a login
// alias's source from the store's tags as the policy load reads it, so it passes each alias the
// load serves and refuses each the load refuses. An alias takes its source's requesters, tier
// and approver, so the source's requesters tag decides nothing of whether it may have one: a
// source whose only requester is its owner, one with no requesters tag at human tier, and one
// whose list names another person each pass. A login no person owns is refused.
func TestProfilesCheckHoldsALoginAliasAsTheLoadDoes(t *testing.T) {
	t.Parallel()
	store := writeTempFile(t, "secrets.json", []byte(`[`+
		`{"name": "projects/example/secrets/agent-secrets-slack-login", "annotations": {"owner": "owner@example.com", "tier": "agent", "type": "slack-login", "requesters": "owner@example.com"}}, `+
		`{"name": "projects/example/secrets/agent-secrets-google-login", "annotations": {"owner": "owner@example.com", "tier": "human", "type": "google-login", "scopes": "calendar.readonly"}}, `+
		`{"name": "projects/example/secrets/agent-secrets-listed-slack-login", "annotations": {"owner": "owner@example.com", "tier": "agent", "type": "slack-login", "requesters": "other@example.com owner@example.com"}}, `+
		`{"name": "projects/example/secrets/agent-secrets-shared-slack-login", "annotations": {"owner": "shared", "tier": "human", "type": "slack-login"}}`+
		`]`))
	for _, c := range []struct {
		name, source string
		code         int
	}{
		{"the owner as the only requester", "SLACK_LOGIN", 0},
		{"no requesters tag at human tier", "GOOGLE_LOGIN", 0},
		{"a list that names another person", "LISTED_SLACK_LOGIN", 0},
		{"a login no person owns", "SHARED_SLACK_LOGIN", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			profiles := `{"profiles": [{"name": "OWNER_ALIAS", "source": "` + c.source + `", "loginAlias": true}]}`
			code, stdout, stderr := checkProfiles(t, profiles, "--secrets-json", store)
			if code != c.code {
				t.Fatalf("profiles check of an alias of %s = exit %d, stdout %q, stderr %q; want exit %d", c.source, code, stdout, stderr, c.code)
			}
			if refused := strings.Contains(stderr, `profile "OWNER_ALIAS": profile-block-mismatch`); refused != (c.code == 1) {
				t.Fatalf("profiles check of an alias of %s wrote stderr %q; want a profile-block-mismatch refusal of OWNER_ALIAS: %t", c.source, stderr, c.code == 1)
			}
		})
	}
}

// TestProfilesCheckRefusesAnAliasOfAnOwnerlessLoginAsTheLoadDoes: the policy load refuses a login
// whose store entry carries no owner tag (owner-tag-missing), and so refuses each alias of it
// (profile-source-missing). `profiles check --secrets-json` reads the owner tag as the load reads
// it, so it refuses the alias with the load's reason and detail (loadRow), and it refuses the
// source for owner-tag-missing. The control, the same login with its owner tag, passes both.
func TestProfilesCheckRefusesAnAliasOfAnOwnerlessLoginAsTheLoadDoes(t *testing.T) {
	t.Parallel()
	const file = `{"profiles": [{"name": "OWNER_LOGIN", "source": "LOGIN", "loginAlias": true}]}`
	for _, secretType := range []string{policy.TypeSlackLogin, policy.TypeGoogleLogin} {
		t.Run(secretType, func(t *testing.T) {
			t.Parallel()
			login := func() memory.Secret {
				return policytest.TypeSecret("LOGIN", faultOwner, policy.TierAgent, secretType, policytest.TypeValue(secretType))
			}
			loadRow{file: file, store: []memory.Secret{login()}}.holds(t)
			ownerless := login()
			delete(ownerless.Tags, policy.TagOwner)
			loadRow{file: file, store: []memory.Secret{ownerless}, profile: "OWNER_LOGIN", reason: policy.ReasonProfileSourceMissing}.holds(t)
			if code, _, stderr := runCheck(t, profilesFile(t, file), "--secrets-json", gcloudList(t, []memory.Secret{ownerless})); code != 1 ||
				!strings.Contains(stderr, `secret "LOGIN": `+policy.ReasonOwnerTagMissing+"\n") {
				t.Fatalf("the check of an ownerless login = exit %d, stderr %q; want exit 1 refusing the secret %s", code, stderr, policy.ReasonOwnerTagMissing)
			}
		})
	}
}
