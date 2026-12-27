package aws_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const roleHubAuthConfig = "authorization { users: [{user: buckets, nkey: UEXAMPLE}] }\njetstream { sync_interval: always }\n"

func requireProvisionBehavior(t *testing.T, job map[string]any, authConfig, servers string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	program := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$PROVISION_RECORD/calls"
printf '%s\n' "${NATS_NKEY_SEED-unset}|${PROVISION_BUCKETS_NKEY_SEED-unset}|${NATS_SERVICE_TOKEN_FILE-unset}|${ENVOY_TOPOLOGY_SETUP-unset}|${ENVOY_TOPOLOGY_DENIED_FAMILIES-unset}" >> "$PROVISION_RECORD/environment"
if [ "$1 $2" = 'topology apply' ]; then
  cp "$ENVOY_TOPOLOGY_AUTH_CONF_FILE" "$PROVISION_RECORD/auth.conf"
  stat -c %a "$ENVOY_TOPOLOGY_AUTH_CONF_FILE" > "$PROVISION_RECORD/config-mode"
fi
if [ "${PROVISION_FAIL_STEP-}" = "$1" ]; then exit 19; fi
`
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "envoy-infra"), []byte(program), 0o755))
	path := filepath.Join(root, "hub's auth.conf")
	script := strings.ReplaceAll(toStrings(job["command"])[0], rendering.ProvisionAuthConfigFile, "'"+strings.ReplaceAll(path, "'", "'\"'\"'")+"'")
	environment := []string{"PATH=" + bin + ":/usr/bin:/bin", "PROVISION_RECORD=" + root, "PROVISION_BUCKETS_NKEY_SEED=fixture-seed"}
	for _, item := range job["environment"].([]any) {
		pair := item.(map[string]any)
		value := pair["value"].(string)
		if pair["name"] == "ENVOY_TOPOLOGY_AUTH_CONF_FILE" {
			value = path
		}
		environment = append(environment, pair["name"].(string)+"="+value)
	}
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", script)
	cmd.Env = environment
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	require.Len(t, lines, 3)
	require.Equal(t, "buckets create --nats "+servers+" --replicas 1 --bucket envoy_interests --bucket envoy_roles --bucket envoy_sessions --bucket envoy_known_sessions --bucket envoy_ci_state", lines[0])
	require.Equal(t, "topology apply --servers "+servers+" --token-file /run/envoy-nats-token/token", lines[1])
	require.Equal(t, "roles generation advance --object postgres://role_generation_provision@"+authorityEndpoint+":5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem --recovery-id bootstrap --create-at 1", lines[2])
	seen, err := os.ReadFile(filepath.Join(root, "environment"))
	require.NoError(t, err)
	require.Equal(t, "fixture-seed|unset|unset|aws|own-release\nunset|unset|unset|aws|own-release\nunset|unset|unset|aws|own-release\n", string(seen))
	written, err := os.ReadFile(filepath.Join(root, "auth.conf"))
	require.NoError(t, err)
	require.Equal(t, authConfig, string(written))
	mode, err := os.ReadFile(filepath.Join(root, "config-mode"))
	require.NoError(t, err)
	require.Equal(t, "600\n", string(mode))
	for _, failure := range []string{"buckets", "topology"} {
		require.NoError(t, os.Remove(filepath.Join(root, "calls")))
		cmd = exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", script)
		cmd.Env = append(append([]string{}, environment...), "PROVISION_FAIL_STEP="+failure)
		output, err = cmd.CombinedOutput()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, "%s", output)
		require.Equal(t, 19, exit.ExitCode())
		calls, err = os.ReadFile(filepath.Join(root, "calls"))
		require.NoError(t, err)
		require.NotContains(t, string(calls), "roles generation advance")
	}
}

func TestProvisionScriptPreservesConfigBytesAndStopsOnFailure(t *testing.T) {
	raw := rendering.ProvisionContainerDefinitions(rendering.Provision{
		Image: exampleDispatchImage, Audience: "envoy-nats", NatsURLs: []string{"nats://example-nats.internal.example:4222"},
		AuthorityAddress: rendering.AuthorityAddress(authorityEndpoint), BucketsSeedArn: bucketsSeedArn,
		HubAuthConfig: roleHubAuthConfig + "# quote ' and shell $value\n", Region: "us-west-2", LogGroup: "/ecs/provision",
	})
	var containers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &containers))
	requireProvisionBehavior(t, containers[0], roleHubAuthConfig+"# quote ' and shell $value\n", "nats://example-nats.internal.example:4222")
}

func requireHubWritesItsExportedConfig(t *testing.T, container map[string]any, configPath, config string) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(root, "nats-server"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	writtenPath := filepath.Join(root, "auth.conf")
	script := strings.ReplaceAll(toStrings(container["command"])[0], configPath, writtenPath)
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", script)
	cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	written, err := os.ReadFile(writtenPath)
	require.NoError(t, err)
	require.Equal(t, config, string(written))
}
