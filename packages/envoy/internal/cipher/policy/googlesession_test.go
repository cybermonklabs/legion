package policy_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// Controls: serve this type at human tier, allow a longer or absent cap, or
// treat its underlying value as a plain string instead of decoding it.
func TestGoogleSessionPolicyRefusals(t *testing.T) {
	t.Parallel()
	const value = `{"kms_key_version":"projects/acme/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/1","issuer":"https://issuer.example.com","audience":"https://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/sessions/providers/broker","kid":"sessions-1","accounts":{"fleet":["dev-box-acme-dev"]}}`
	for _, row := range []struct{ name, tier, grant, stored, refusal string }{
		{"hour at agent tier", "agent", "1h", value, ""},
		{"shorter grant", "agent", "30m", value, ""},
		{"human tier", "human", "1h", value, "type-agent-tier"},
		{"over an hour", "agent", "1h1s", value, "max-grant-required"},
		{"missing cap", "agent", "", value, "max-grant-required"},
		{"missing key id", "agent", "1h", strings.Replace(value, `"kid":"sessions-1",`, "", 1), "value-malformed"},
		{"issuer without HTTPS", "agent", "1h", strings.Replace(value, "https://issuer", "http://issuer", 1), "value-malformed"},
		{"no account policy", "agent", "1h", strings.Replace(value, `{"fleet":["dev-box-acme-dev"]}`, "{}", 1), "value-malformed"},
		{"empty account list", "agent", "1h", strings.Replace(value, `["dev-box-acme-dev"]`, "[]", 1), "value-malformed"},
		{"invalid account", "agent", "1h", strings.Replace(value, "dev-box-acme-dev", "not-a-runtime-account", 1), "value-malformed"},
		{"duplicate service", "agent", "1h", strings.Replace(value, `"fleet":["dev-box-acme-dev"]`, `"fleet":["dev-box-acme-dev"],"fleet":["dev-box-other-dev"]`, 1), "value-malformed"},
		{"unknown field", "agent", "1h", strings.Replace(value, `"kid":`, `"unexpected":"do-not-quote-this-value","kid":`, 1), "value-malformed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const name = "SESSION"
			secret := policytest.Secret(name, policy.OwnerShared, row.tier, row.stored)
			secret.Tags[policy.TagType] = "google-session"
			if row.grant != "" {
				secret.Tags[policy.TagMaxGrant] = row.grant
			}
			set := policytest.Current(t, memory.New(secret)).Get()
			got, served := set.Secrets[name]
			if row.refusal == "" {
				if !served || got.Type() != "google-session" {
					t.Fatalf("secret not served as google-session: %v", set.Refused)
				}
				return
			}
			if ref := set.Refused[policytest.ID(name)]; served || ref.Reason != row.refusal || strings.Contains(ref.Detail, "do-not-quote-this-value") {
				t.Fatalf("served %t, refusal %v, want %s without stored values", served, ref, row.refusal)
			}
		})
	}
}

// A secret that a service owns is that service's own. A person signed in on the service's VM proves
// the service to a google-session secret's requesters and to no other rule, so the list admits them
// and the owner still refuses them. Controls: decide the owner on GoogleSessionService, and the
// person is granted the owned secret; match an ordinary secret's list against it, and the person is
// granted that one.
func TestAPersonOnAServicesVMIsNeverTheServiceThatOwnsAGoogleSession(t *testing.T) {
	t.Parallel()
	const service = "fleet"
	person := policy.Requester{Operator: "ada@example.com", GoogleSessionService: service}
	machine := policy.Requester{Service: service, GoogleSessionService: service}
	session := func(name, owner, requesters string) memory.Secret {
		secret := policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGoogleSession, policytest.TypeValue(policy.TypeGoogleSession))
		if requesters != "" {
			secret.Tags[policy.TagRequesters] = requesters
		}
		return secret
	}
	set := policytest.Current(t, memory.New(
		session("OWNED", service, ""),
		session("OWNED_AND_LISTED", service, service),
		session("SHARED_AND_LISTED", policy.OwnerShared, service),
		policytest.ListedSecret("ORDINARY_AND_LISTED", policy.OwnerShared, policy.TierAgent, service, "v"),
	), service).Get()
	for name, want := range map[string]struct{ person, machine string }{
		"OWNED":               {policy.Deny, policy.Automatic},
		"OWNED_AND_LISTED":    {policy.Deny, policy.Automatic},
		"SHARED_AND_LISTED":   {policy.Automatic, policy.Automatic},
		"ORDINARY_AND_LISTED": {policy.Deny, policy.Automatic},
	} {
		for who, row := range map[string]struct {
			requester policy.Requester
			want      string
		}{"the person": {person, want.person}, "the service's machine": {machine, want.machine}} {
			if got, err := set.Evaluate(name, row.requester); err != nil || got.Outcome != row.want {
				t.Errorf("%s asks for %s: %+v, %v; want %s", who, name, got, err, row.want)
			}
		}
	}
}
