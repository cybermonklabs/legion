package aws_test

import (
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	airlockBroker       = "https://broker.example"
	airlockProxy        = "https://airlock.internal.example:13381"
	airlockCA           = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/airlock-ca-AbCdEf"
	airlockAudience     = "example-broker-machine"
	airlockBrokerSource = "urn:pulumi:s::p::envoy-infra:aws:SecretsBroker::example-broker"
)

func dispatchAirlockInputs(t *testing.T, airlock map[string]property.Value) map[string]property.Value {
	t.Helper()
	fields := map[string]property.Value{"audience": property.New(airlockAudience)}
	for key, value := range map[string]string{
		"brokerUrl": airlockBroker, "proxyUrl": airlockProxy, "caCertificateSecretArn": airlockCA,
	} {
		fields[key] = property.New(value).WithDependencies([]resource.URN{airlockBrokerSource})
	}
	for key, value := range airlock {
		fields[key] = value
	}
	in := inputs(t, *seedDispatchArgs(), fromUpstream)
	in["airlock"] = property.New(property.NewMap(fields))
	return in
}

func dispatchAirlockChildren(t *testing.T) map[string]pulumitest.Registration {
	t.Helper()
	m, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, nil))
	require.NoError(t, err)
	return childrenOf(t, m)
}

func TestDispatchConstructTakesTheAirlockFromBrokerOutputs(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, secrets := dispatchContainerOf(t, children)
	require.Equal(t, airlockBroker, env["DISPATCH_BROKER_URL"])
	require.Equal(t, airlockProxy, env["DISPATCH_BROKER_PROXY_URL"])
	require.True(t, filepath.IsAbs(env["DISPATCH_BROKER_CA_FILE"]))
	require.NotEmpty(t, env["DISPATCH_BROKER_AWS_TOKEN_FILE"])
	require.Contains(t, children["dispatch-task"].RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), airlockBrokerSource)
	found := false
	for _, valueFrom := range secrets {
		found = found || valueFrom == airlockCA
	}
	require.True(t, found, "Dispatch's container needs the trust bundle from its Secrets Manager reference")
	read := children["dispatch-execution-secrets-read"]
	require.Contains(t, read.Inputs["policy"].StringValue(), `"`+airlockCA+`"`)
	require.Contains(t, read.RPC.GetPropertyDependencies()["policy"].GetUrns(), airlockBrokerSource)
}

func TestDispatchAirlockRejectsInvalidDependencies(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"proxyUrl", "http://airlock.internal.example:13381"},
		{"brokerUrl", "http://broker.example"},
		{"proxyUrl", "https://user:fixture-password@airlock.internal.example"},
		{"caCertificateSecretArn", ""},
		{"caCertificateSecretArn", "arn:aws:iam::123456789012:role/example"},
		{"audience", " "},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			_, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, map[string]property.Value{tc.field: property.New(tc.value)}))
			require.ErrorContains(t, err, "airlock."+tc.field)
			require.NotContains(t, err.Error(), "fixture-password")
		})
	}
}

func TestDispatchAirlockWaitsForTheAudienceScopedTaskToken(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, _ := dispatchContainerOf(t, children)
	containerByName := make(map[string]map[string]any)
	for _, c := range containerDefinitions(t, children, "dispatch-task") {
		containerByName[c["name"].(string)] = c
	}
	tokenDir := filepath.Dir(env["DISPATCH_BROKER_AWS_TOKEN_FILE"])
	require.True(t, filepath.IsAbs(tokenDir))
	var tokenVolume string
	for _, entry := range containerByName["dispatch"]["mountPoints"].([]any) {
		mount := entry.(map[string]any)
		if mount["containerPath"] == tokenDir {
			require.Equal(t, true, mount["readOnly"])
			tokenVolume = mount["sourceVolume"].(string)
		}
	}
	require.NotEmpty(t, tokenVolume)
	require.Contains(t, containerByName["dispatch"]["dependsOn"], map[string]any{"containerName": tokenVolume, "condition": "HEALTHY"})
	require.Contains(t, containerByName[tokenVolume]["mountPoints"], map[string]any{"containerPath": tokenDir, "sourceVolume": tokenVolume, "readOnly": false})
	require.Contains(t, inputsOf(t, children, "dispatch-task")["volumes"], map[string]any{"name": tokenVolume})

	var mintPolicy pulumitest.Registration
	for _, child := range children {
		document, ok := child.Inputs["policy"]
		if ok && document.IsString() && strings.Contains(document.StringValue(), "sts:GetWebIdentityToken") {
			mintPolicy = child
			var doc struct {
				Statement []struct{ Condition map[string]map[string]any }
			}
			require.NoError(t, json.Unmarshal([]byte(document.StringValue()), &doc))
			require.Len(t, doc.Statement, 1)
			audience := doc.Statement[0].Condition["ForAllValues:StringEquals"]["sts:IdentityTokenAudience"]
			require.Equal(t, []any{airlockAudience}, audience)
		}
	}
	require.NotNil(t, mintPolicy.RPC, "Dispatch's task role needs permission to mint the broker token")
	require.True(t, slices.ContainsFunc(mintPolicy.RPC.GetPropertyDependencies()["role"].GetUrns(), func(urn string) bool {
		return strings.HasSuffix(urn, "::dispatch-task-role")
	}), "the policy must attach to Dispatch's task role")
	require.True(t, slices.ContainsFunc(children["dispatch-task"].RPC.GetDependencies(), func(urn string) bool {
		return strings.HasSuffix(urn, "::"+mintPolicy.Name)
	}), "ECS must wait for the token mint permission")
}

func TestDispatchAirlockBootstrapWritesOnlyTheTrustBundle(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, secrets := dispatchContainerOf(t, children)
	var certificateEnv string
	for name, valueFrom := range secrets {
		if valueFrom == airlockCA {
			certificateEnv = name
		}
	}
	require.NotEmpty(t, certificateEnv)
	require.True(t, filepath.IsAbs(env["DISPATCH_BROKER_CA_FILE"]))
	var command string
	for _, c := range containerDefinitions(t, children, "dispatch-task") {
		if c["name"] == "dispatch" {
			command = c["command"].([]any)[0].(string)
		}
	}
	require.NotEmpty(t, command)
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	for _, tc := range []struct {
		name, bundle string
		valid        bool
	}{
		{"certificate bundle", certificate + certificate, true},
		{"certificate with a private key", certificate + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("private-material")})), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			caFile := filepath.Join(home, "trust", "ca.pem")
			program := strings.NewReplacer("/home/envoy", home, "/usr/local/bin/envoy-dispatch", "/bin/true").Replace(command)
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-ec", program)
			cmd.Env = []string{"DISPATCH_BROKER_CA_FILE=" + caFile, certificateEnv + "=" + tc.bundle, "DISPATCH_LEGION_ENVOY_CONFIG={}"}
			out, err := cmd.CombinedOutput()
			if !tc.valid {
				require.Error(t, err)
				require.NoFileExists(t, caFile)
				require.NotContains(t, string(out), "private-material")
				return
			}
			require.NoError(t, err, "%s", out)
			got, err := os.ReadFile(caFile)
			require.NoError(t, err)
			require.Equal(t, tc.bundle, string(got))
			info, err := os.Stat(caFile)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		})
	}
}
