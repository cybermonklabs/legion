package requests

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// TestAirlockValuesCarryTheMintedScope: AirlockValues answers, beside each github-app name behind
// the airlock whose value is one installation token per account, the scope those tokens were
// minted for (GitHubDelegation), which the proxy states to the GitHub gateway: the stored secret
// the profile is cut from, the profile's permissions, and the minted scope's repositories in lower
// case and sorted - a target's where the request named one, else the profile's, and nil for a
// profile of every repository. A profile whose value is one bare token carries none.
func TestAirlockValuesCarryTheMintedScope(t *testing.T) {
	t.Parallel()
	m, enrollmentID, key := targetFixture(t, policy.TierAgent, policytest.KindsFile(
		`{"name": "GITHUB_READ", "source": "APP_KEY", "proxy": "github", "github": {"accounts": ["acme", "ada"], "repositories": ["ada/Proofs", "acme/site", "ada/lean"], "permissions": {"contents": "read", "metadata": "read"}}}`,
		`{"name": "GITHUB_EVERY", "source": "APP_KEY", "proxy": "github", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`,
		`{"name": "GITHUB_ADA_TOKEN", "source": "APP_KEY", "proxy": "github", "github": {"accounts": ["ada"], "repositories": ["ada/lean"], "permissions": {"metadata": "read"}, "value": "token"}}`,
	))
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	m.Minters = map[string]Minter{
		policy.TypeGitHubApp: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub.Value == githubname.ValueToken {
				return secrets.Minted{Value: "ghs_bare-token-of-ada"}, nil
			}
			entries := make([]string, len(req.GitHub.Accounts))
			for i, account := range req.GitHub.Accounts {
				entries[i] = fmt.Sprintf(`%q:{"installation_id":%d,"token":"ghs_token-of-%s","expires_at":"2100-01-01T00:00:00Z"}`, account, 40+i, account)
			}
			return secrets.Minted{Value: `{"installations":{` + strings.Join(entries, ",") + `}}`, Accounts: req.GitHub.Accounts}, nil
		},
	}
	read := map[string]string{"contents": "read", "metadata": "read"}
	for _, row := range []struct {
		what, name string
		locations  []string
		want       *GitHubDelegation
	}{
		{"a target of one repository", "GITHUB_READ", []string{"https://github.com/ada/proofs"},
			&GitHubDelegation{Source: "APP_KEY", Repositories: []string{"ada/proofs"}, Permissions: read}},
		{"a target of one account", "GITHUB_READ", []string{"https://github.com/ada"},
			&GitHubDelegation{Source: "APP_KEY", Repositories: []string{"ada/lean", "ada/proofs"}, Permissions: read}},
		{"no target", "GITHUB_READ", nil,
			&GitHubDelegation{Source: "APP_KEY", Repositories: []string{"acme/site", "ada/lean", "ada/proofs"}, Permissions: read}},
		{"a profile of every repository", "GITHUB_EVERY", nil,
			&GitHubDelegation{Source: "APP_KEY", Permissions: map[string]string{"metadata": "read"}}},
		{"a bare token", "GITHUB_ADA_TOKEN", nil, nil},
	} {
		t.Run(row.what, func(t *testing.T) {
			request, err := m.Create(t.Context(), enrollmentID, signTargetRequest(t, m, key, row.name, row.locations...), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(%s %v) = %+v, %v; want a grant", row.name, row.locations, request, err)
			}
			values, _, err := m.AirlockValues(t.Context(), *request.GrantID)
			if err != nil {
				t.Fatalf("AirlockValues: %v", err)
			}
			held, ok := values[row.name]
			if !ok {
				t.Fatalf("AirlockValues = %v; want %s", values, row.name)
			}
			if !reflect.DeepEqual(held.GitHubDelegation, row.want) {
				t.Fatalf("%s's delegation = %+v; want %+v", row.name, held.GitHubDelegation, row.want)
			}
		})
	}
}
