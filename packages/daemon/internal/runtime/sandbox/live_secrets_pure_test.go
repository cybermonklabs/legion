//go:build e2e

// The Stage 4a agent-secrets checks' pure logic: whether this run's broker inputs are
// set at all, the audience the deployment's daemons enroll their pods for, and the shell-quoting
// `agent-secrets <args>` runs through kubectl exec with. None of it touches a cluster.
// live_secrets_test.go's secretsBlocked is a thin e2e-tagged wrapper over agentSecretsBlockReason
// below, reading the fields off *liveRig it needs.
package sandbox

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func deploymentBrokerAudience(configMaps []byte) (string, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(configMaps, &list); err != nil {
		return "", fmt.Errorf("reading the namespace's ConfigMaps: %v", err)
	}
	daemons := map[string][]string{}
	for _, item := range list.Items {
		text, ok := item.Data["legion.yaml"]
		if !ok {
			continue
		}
		var file struct {
			Runtime struct {
				Kubernetes struct {
					AgentSecrets *struct {
						Audience string `yaml:"audience"`
					} `yaml:"agent_secrets"`
				} `yaml:"kubernetes"`
			} `yaml:"runtime"`
		}
		if err := yaml.Unmarshal([]byte(text), &file); err != nil {
			return "", fmt.Errorf("ConfigMap %s: legion.yaml: %v", item.Metadata.Name, err)
		}
		if block := file.Runtime.Kubernetes.AgentSecrets; block != nil {
			audience := cmp.Or(block.Audience, config.DefaultAgentSecretsAudience)
			daemons[audience] = append(daemons[audience], item.Metadata.Name)
		}
	}
	audiences := slices.Sorted(maps.Keys(daemons))
	switch len(audiences) {
	case 0:
		return config.DefaultAgentSecretsAudience, nil
	case 1:
		return audiences[0], nil
	}
	each := make([]string, len(audiences))
	for i, audience := range audiences {
		each[i] = audience + " (" + strings.Join(daemons[audience], ", ") + ")"
	}
	return "", fmt.Errorf("the namespace's daemons enroll their pods for different broker audiences: %s", strings.Join(each, "; "))
}

func agentSecretsBlockReason(url, autoSHA, bin, tokenFile string) string {
	var missing []string
	for name, value := range map[string]string{
		"LEGION_E2E_AGENT_SECRETS_URL":         url,
		"LEGION_E2E_AGENT_SECRETS_AUTO_SHA256": autoSHA, "LEGION_E2E_AGENT_SECRETS_BIN": bin,
		"LEGION_E2E_AGENT_SECRETS_ACCOUNT": tokenFile,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	slices.Sort(missing)
	return "no broker for this run: " + strings.Join(missing, ", ") + " unset (the production broker with Plan D's rules and a ServiceAccount its BROKER_SERVICE_LOGINS names supply them)"
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
