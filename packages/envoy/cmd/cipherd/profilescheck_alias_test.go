package main

import (
	"strings"
	"testing"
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
