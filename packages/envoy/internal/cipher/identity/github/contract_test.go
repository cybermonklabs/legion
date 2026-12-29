package github_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/identitytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const contractRun = "example-org/example-repo/.github/workflows/release.yaml@refs/heads/main"

func TestGitHubRunsTheIdentityContract(t *testing.T) {
	claims := map[string]any{
		"repository": "example-org/example-repo", "workflow_ref": contractRun, "job_workflow_ref": contractRun, "ref": "refs/heads/main",
	}
	identitytest.Contract(t, identitytest.Fixture{
		New: func(t *testing.T, issuer string, keys *oidc.Keys, audience string) identity.Provider {
			p, err := github.New(github.Config{
				Issuer: issuer, Audience: audience, Keys: keys,
				Workflows: []github.WorkflowEntry{{
					Repository: "example-org/example-repo", Workflow: ".github/workflows/release.yaml", Ref: "refs/heads/main",
					Project: "ACME", Person: "ada@example.com",
				}},
			})
			if err != nil {
				t.Fatalf("github.New: %v", err)
			}
			return p
		},
		Kind:     github.Kind,
		Audience: "https://broker.example",
		Trades:   []identitytest.TradeFixture{{TokenType: github.SubjectTokenType, Claims: claims, WantPrincipal: "workflow:" + contractRun}},
	})
}
