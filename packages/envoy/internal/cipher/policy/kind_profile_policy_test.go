package policy_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

func TestKindAndProfileBothLimitRequests(t *testing.T) {
	t.Parallel()
	const (
		kindOnly = "KIND_ONLY"
		profile  = "WITH_PROFILE"
		host     = "api.anthropic.com"
		allow    = `[
			{"method":"GET","pathPrefix":"/v1/organizations/"},
			{"method":"POST","pathPrefix":"/v1/organizations/"},
			{"method":"DELETE","pathPrefix":"/v1/organizations/"}
		]`
	)
	secret := func(name string) memory.Secret {
		value := policytest.TypeSecret(name, "owner@example.com", policy.TierHuman,
			policy.TypeAnthropicFederation, policytest.TypeValue(policy.TypeAnthropicFederation))
		value.Tags[policy.TagAdmin] = policy.AdminTrue
		return policytest.Proxied(value, "anthropic")
	}
	store := memory.New(secret(kindOnly), policytest.Narrowed(secret(profile)))
	kinds := `[{"name":"anthropic","hosts":["` + host + `"],"headers":["Authorization"],
		"variables":["ANTHROPIC_ADMIN_TOKEN"],"ways":["mint"],"max_grant":"1h","allow":` + allow + `}]`
	file := policytest.KindsFileOf(kinds, `{"name":"`+profile+`","allow":`+allow+`}`)
	rules := policytest.ProfiledCurrent(t, store, file, daemonService).Get().ProxyRules()
	decide := func(rules proxyrules.Rules, name, method, path string) bool {
		const placeholder = "agent-secrets-placeholder-test"
		req := &proxyrules.Request{
			ConnectHost: host, ConnectPort: 443, SNI: host, HostHeader: host,
			Method: method, Path: path, RawPath: path,
			Headers: [][2]string{{"Authorization", "Bearer " + placeholder}},
		}
		allowed, _ := proxyrules.Decide(rules, proxyrules.Grant{Secret: name, Placeholder: placeholder}, "synthetic-token", req)
		return allowed
	}
	for _, name := range []string{kindOnly, profile} {
		for _, tc := range []struct {
			method, path string
			allowed      bool
		}{
			{"GET", "/v1/organizations/workspaces", true},
			{"POST", "/v1/organizations/workspaces", true},
			{"DELETE", "/v1/organizations/workspaces/w1", true},
			{"POST", "/v1/oauth/token", false},
			{"POST", "/v1/messages", false},
			{"PUT", "/v1/organizations/workspaces/w1", false},
		} {
			if got := decide(rules, name, tc.method, tc.path); got != tc.allowed {
				t.Errorf("%s: %s %s allowed = %t, want %t", name, tc.method, tc.path, got, tc.allowed)
			}
		}
	}

	open := proxyrules.Rules{Names: rules.Names}
	for _, kind := range rules.Kinds {
		kind.Allow = nil
		open.Kinds = append(open.Kinds, kind)
	}
	if !decide(open, kindOnly, "POST", "/v1/messages") {
		t.Error("removing the kind's limit did not allow a request with no narrower profile")
	}
	if decide(open, profile, "POST", "/v1/messages") {
		t.Error("removing the kind's limit also removed the profile's limit")
	}
}
