package leakguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// A deployment's machine names and its company's repository are not private, so the guard
// refuses no write to a public repository for naming them. An environment that names a gitleaks
// rule file refusing both, in LEGION_PRIVATE_NAME_RULES_FILE, changes nothing: the guard reads no
// such variable and runs no rule file of the deployment's. A credential is still refused, by the
// credential rules (CheckCredentials), a Dispatch agent token and a GitHub token alike.
func TestAWriteNamingTheDeploymentsHostAndRepositoryPasses(t *testing.T) {
	const (
		host = "vm-1.example.internal"
		repo = "theorem-labs/agent-infra"
		text = "Deployed to " + host + "\n\nThe runner of " + repo + " answers at " + host + ".\n"
	)
	rules := filepath.Join(t.TempDir(), "names.toml")
	if err := os.WriteFile(rules, []byte(`[[rules]]
id = "deployment-host"
description = "names a machine of the deployment"
regex = '''vm-1[.]example[.]internal'''

[[rules]]
id = "company-repository"
description = "names the company's repository"
regex = '''theorem-labs/agent-infra'''
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		name  string
		write func(ctx context.Context, guard *Guard) error
	}{
		{"Push", func(ctx context.Context, guard *Guard) error {
			return guard.Push(ctx, PushRequest{
				Dir:     t.TempDir(),
				Remote:  "origin",
				URL:     "https://github.com/" + repo + ".git",
				Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: noSHA, RemoteRef: "refs/heads/" + repo + "/" + host, RemoteSHA: noSHA}},
			})
		}},
		{"GhCall", func(ctx context.Context, guard *Guard) error {
			_, err := guard.GhCall(ctx, GhRequest{Args: []string{"pr", "create", "--repo", repo, "--title", "Deployed to " + host, "--body", text}})
			return err
		}},
		{"Text", func(ctx context.Context, guard *Guard) error {
			return guard.Text(ctx, text)
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			guard := New(Options{
				Check:      leakguardtest.Write(t, t.TempDir(), passes),
				Visibility: answers(Public, nil),
				Env:        append(fixtureenv.Isolated(t.TempDir()), "LEGION_PRIVATE_NAME_RULES_FILE="+rules),
			})
			if err := entry.write(bound(t), guard); err != nil {
				t.Fatalf("a write naming %s and %s: %v, want it cleared", host, repo, err)
			}
		})
	}
	for _, credential := range []struct{ name, token string }{
		{"a Dispatch agent token", plantedAgentToken},
		{"a GitHub token", plantedGitHubToken},
	} {
		t.Run(credential.name, func(t *testing.T) {
			err := CheckCredentials(bound(t), "the text", text+"the token is "+credential.token+"\n")
			if refused := refusal(t, err); refused.By != byCredentialRules {
				t.Errorf("%s was refused by %q, want the credential rules", credential.name, refused.By)
			}
		})
	}
}
