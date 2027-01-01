package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

// The ordinary grade's GitHub App secret is the broker's own: it carries no owner or tier tag,
// so the policy never serves it to anyone. broker_unservable_secrets, which pages, leaves it out
// while it has the shape the broker reads it in (policy.BrokerCredentialFault): refused for its
// missing owner tag, with no tier tag, a GitHub App type and a value. It counts it, as any
// secret, when the policy refuses it for anything else, such as an owner tag that names nobody,
// and also when the policy refuses it for its missing owner tag but it carries a tier tag, which
// the broker's own read of it refuses. The config names it as an agent secret, and the store
// keys it by that name's slug. An unrelated secret with no owner tag still counts.
func TestOrdinaryGradeAppSecretIsLeftUncountedOnlyInTheShapeTheBrokerReads(t *testing.T) {
	t.Parallel()
	const (
		service       = "example-grade-writer"
		writerAccount = "system:serviceaccount:example:grade-writer"
		unrelated     = `secret="example/agent-secrets/unrelated-key",reason="owner-tag-missing",owner=""`
	)
	for _, tc := range []struct {
		name, appTags string
		want          map[string]float64
	}{
		{"no owner tag", `{"type": "github-app-kms"}`, map[string]float64{unrelated: 1}},
		{"an owner tag that names nobody", `{"type": "github-app-kms", "owner": "octocat"}`, map[string]float64{
			unrelated: 1, `secret="example/agent-secrets/ordinary-grade-app",reason="owner-tag-malformed",owner=""`: 1,
		}},
		{"no owner tag but a tier tag", `{"type": "github-app-kms", "tier": "agent"}`, map[string]float64{
			unrelated: 1, `secret="example/agent-secrets/ordinary-grade-app",reason="owner-tag-missing",owner=""`: 1,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issuer := oidctest.New(t)
			configPath := filepath.Join(t.TempDir(), "ordinary-grade.json")
			config := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": 123,
		"github_owner": "example",
		"github_app_secret": "ORDINARY_GRADE_APP",
		"protected_workflow": "example/grader/.github/workflows/grade.yml",
		"protected_workflow_ref": "refs/tags/reviewed",
		"publication_bucket": "example-ordinary-grade-copies",
		"shared_layout_repository": "example/shared-grades",
		"installers": [{"operator": "operator@example.com"}]
	}`, service, issuer.URL(), writerAccount)
			if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			memorySecrets := `{"secrets": [
		{"name": "example/agent-secrets/ordinary-grade-app", "tags": ` + tc.appTags + `, "value": "app"},
		{"name": "example/agent-secrets/unrelated-key", "tags": {"tier": "agent"}, "value": "unrelated"}
	]}`
			broker := startBroker(t, brokerOptions{Env: append(signInOffEnv(),
				"BROKER_DATABASE_URL="+storetest.URL(t),
				"BROKER_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_PUBLIC_URL=http://127.0.0.1:0",
				"BROKER_SECRETS_STORE=memory",
				"BROKER_MEMORY_SECRETS_FILE="+writeTempFile(t, "memory-secrets.json", []byte(memorySecrets)),
				"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
				"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod",
				"BROKER_SERVICES="+service+"="+writerAccount,
				"BROKER_ORDINARY_GRADE_CONFIG_FILE="+configPath,
			)})
			unservable := scrapeMetric(t, broker.MetricsAddr(t), "broker_unservable_secrets")
			if !maps.Equal(unservable, tc.want) {
				t.Fatalf("broker_unservable_secrets with the ordinary grade's App secret stored reads %v; want %v", unservable, tc.want)
			}
		})
	}
}
