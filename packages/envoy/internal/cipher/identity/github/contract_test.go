package github_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/identitytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/idtoken"
)

const contractRun = "example-org/example-repo/.github/workflows/release.yaml@refs/heads/main"

func TestGitHubRunsTheIdentityContract(t *testing.T) {
	claims := map[string]any{
		"repository": "example-org/example-repo", "workflow_ref": contractRun, "job_workflow_ref": contractRun, "ref": "refs/heads/main",
	}
	identitytest.Contract(t, identitytest.Fixture{
		New: func(t *testing.T, issuer string, keys *idtoken.Keys, audience string) identity.Provider {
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

func TestPrincipalSpellsTodaysWorkflowPrincipal(t *testing.T) {
	got := github.Principal("example-org/example-repo", ".github/workflows/release.yaml", "refs/heads/main")
	if want := "workflow:" + contractRun; got != want {
		t.Fatalf("Principal = %q, want %q", got, want)
	}
}

// TestTheWorkflowTypeIsSingleUse: a workflow run mints a fresh token per request, so the exchange
// refuses one presented twice (its jti), and a leaked one cannot be replayed.
func TestTheWorkflowTypeIsSingleUse(t *testing.T) {
	p, err := github.New(github.Config{})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	types := p.TokenTypes()
	if len(types) != 1 || types[0].Name != github.SubjectTokenType || !types[0].SingleUse {
		t.Fatalf("TokenTypes() = %+v, want the one workflow-run type, single use", types)
	}
}
