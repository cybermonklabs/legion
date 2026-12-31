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

func TestDispatchAirlockConnectsSharedVPC(t *testing.T) {
	brokerMocks, brokerResponse, err := constructBroker(t, map[string]property.Value{
		"vpcId":             fromUpstream("vpc-example"),
		"subnetIds":         brokerStrings("subnet-a", "subnet-b"),
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(brokerAirlockTestSettings()),
	}, false)
	require.NoError(t, err)
	brokerChildren := brokerConstructChildren(t, brokerMocks)
	balancer := brokerChildren["agent-secrets-airlock-nlb"]
	require.NotNil(t, balancer.RPC)
	dependency := resource.URN(balancer.RPC.GetParent())
	group := brokerResponse.State.Get("airlockSecurityGroupId")
	if !group.IsString() {
		t.Error("broker Construct must export Airlock group to the caller")
		group = property.New(balancer.Inputs["securityGroups"].ArrayValue()[0].StringValue())
	}
	proxyGroup := group.AsString()
	require.NotEmpty(t, proxyGroup)
	in := dispatchAirlockInputs(t, map[string]property.Value{
		"brokerUrl":              brokerResponse.State.Get("brokerUrl").WithDependencies([]resource.URN{dependency}),
		"proxyUrl":               brokerResponse.State.Get("airlockProxyUrl").WithDependencies([]resource.URN{dependency}),
		"caCertificateSecretArn": brokerResponse.State.Get("airlockCaCertificateSecretArn").WithDependencies([]resource.URN{dependency}),
		"proxySecurityGroupId":   group.WithDependencies([]resource.URN{dependency}),
	})
	m, response, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	taskGroup := response.State.Get("taskSecurityGroupId").AsString()
	require.NotEmpty(t, taskGroup)
	var routes []pulumitest.Registration
	for _, child := range children {
		if child.Type != "aws:ec2/securityGroupRule:SecurityGroupRule" {
			continue
		}
		group, source := child.Inputs["securityGroupId"], child.Inputs["sourceSecurityGroupId"]
		if (group.IsString() && group.StringValue() == proxyGroup) || (source.IsString() && source.StringValue() == proxyGroup) {
			routes = append(routes, child)
		}
	}
	require.Len(t, routes, 2, "only the Dispatch task group and the Airlock group exchange traffic on the proxy port")
	directions := make(map[string][]string)
	for _, route := range routes {
		p := route.Inputs
		require.Equal(t, "tcp", p["protocol"].StringValue())
		require.Equal(t, 13381.0, p["fromPort"].NumberValue())
		require.Equal(t, 13381.0, p["toPort"].NumberValue())
		require.NotContains(t, p, resource.PropertyKey("cidrBlocks"))
		require.NotContains(t, p, resource.PropertyKey("ipv6CidrBlocks"))
		directions[p["type"].StringValue()] = []string{p["securityGroupId"].StringValue(), p["sourceSecurityGroupId"].StringValue()}
		requireWaitsFor(t, children, "dispatch-service", route.Name)
		require.Contains(t, route.RPC.GetDependencies(), string(dependency))
	}
	require.Equal(t, []string{taskGroup, proxyGroup}, directions["egress"])
	require.Equal(t, []string{proxyGroup, taskGroup}, directions["ingress"])
	role := response.State.Get("taskRoleArn")
	require.True(t, role.IsString(), "Dispatch must export the role ECS assumes")
	taskRole := role.AsString()
	require.NotEmpty(t, taskRole)
	require.Equal(t, children["dispatch-task"].Inputs["taskRoleArn"].StringValue(), taskRole)
}

func TestDispatchAirlockDecryptsOnlyItsBundle(t *testing.T) {
	const bundleKey = "arn:aws:kms:us-west-2:123456789012:key/181d1341-67f2-4af1-86e2-2028877939f0"
	for _, tc := range []struct {
		name, key string
		reject    bool
	}{
		{name: "AWS-managed key"},
		{name: "customer-managed key", key: bundleKey},
		{name: "an alias is not an exact key ARN", key: "arn:aws:kms:us-west-2:123456789012:alias/example", reject: true},
		{name: "a key in another region cannot decrypt this secret", key: strings.Replace(bundleKey, "us-west-2", "us-east-1", 1), reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]property.Value{}
			if tc.key != "" {
				fields["caCertificateKmsKeyArn"] = property.New(tc.key).WithDependencies([]resource.URN{airlockBrokerSource})
			}
			m, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, fields))
			if tc.reject {
				require.ErrorContains(t, err, "airlock.caCertificateKmsKeyArn")
				return
			}
			require.NoError(t, err)
			children := childrenOf(t, m)
			var decryptPolicies []string
			for name, child := range children {
				p, ok := child.Inputs["policy"]
				if child.Type != "aws:iam/rolePolicy:RolePolicy" || !ok || !p.IsString() {
					continue
				}
				if !slices.ContainsFunc(child.RPC.GetPropertyDependencies()["role"].GetUrns(), func(urn string) bool {
					return strings.HasSuffix(urn, "::dispatch-execution-role") || strings.HasSuffix(urn, "::dispatch-task-role")
				}) {
					continue
				}
				var document struct {
					Statement []struct {
						Action    any
						Effect    string
						Resource  any
						Condition map[string]map[string]any
					}
				}
				require.NoError(t, json.Unmarshal([]byte(p.StringValue()), &document))
				for _, rule := range document.Statement {
					switch action := rule.Action.(type) {
					case string:
						if action != "kms:Decrypt" && action != "kms:*" && action != "*" {
							continue
						}
					case []any:
						if !slices.Contains(action, any("kms:Decrypt")) && !slices.Contains(action, any("kms:*")) && !slices.Contains(action, any("*")) {
							continue
						}
					default:
						continue
					}
					decryptPolicies = append(decryptPolicies, name)
					require.NotEmpty(t, tc.key, "Dispatch must not need decrypt rights for an AWS-managed certificate secret")
					require.Equal(t, "Allow", rule.Effect)
					require.Equal(t, "kms:Decrypt", rule.Action, "the permission cannot grant any other key action")
					require.Equal(t, tc.key, rule.Resource, "a different key must be denied")
					require.Equal(t, "secretsmanager.us-west-2.amazonaws.com", rule.Condition["StringEquals"]["kms:ViaService"], "a direct KMS call must be denied")
					require.Equal(t, airlockCA, rule.Condition["StringEquals"]["kms:EncryptionContext:SecretARN"], "a different secret under the same key must be denied")
					requireWaitsFor(t, children, name, "dispatch-execution-role")
					requireWaitsFor(t, children, "dispatch-task", name)
				}
			}
			if tc.key != "" {
				require.Len(t, decryptPolicies, 1, "only the ECS execution role loads the Airlock public certificate")
			}
		})
	}
}

func brokerAirlockTestSettings() map[string]property.Value {
	return map[string]property.Value{
		"caCertificateSecretArn": fromUpstream(airlockCA),
		"caKeySecretArn":         fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/ca-key-AbCdEf"),
		"certificateArn":         fromUpstream("arn:aws:acm:us-west-2:123456789012:certificate/example-proxy"),
		"hostname":               property.New("airlock.internal.example"),
		"privateZoneId":          fromUpstream("ZEXAMPLE"),
		"clientSecurityGroupIds": brokerStrings("sg-other-authorized-client"),
	}
}

func TestSecretsBrokerAirlockChecksTheProxySocket(t *testing.T) {
	settings := brokerAirlockTestSettings()
	m, response, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(settings),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	check := children["agent-secrets-airlock-target-group"].Inputs["healthCheck"].ObjectValue()
	require.Equal(t, "TCP", check["protocol"].StringValue(), "a live API without an Airlock socket must fail the Airlock health check")
	require.Equal(t, "traffic-port", check["port"].StringValue())
	application := children["agent-secrets-broker-target-group"].Inputs["healthCheck"].ObjectValue()
	require.Equal(t, "/healthz", application["path"].StringValue(), "the API must still test database readiness")
	group := response.State.Get("airlockSecurityGroupId").AsString()
	require.NotEmpty(t, group)
	balancer := children["agent-secrets-airlock-nlb"].Inputs
	require.True(t, balancer["internal"].BoolValue())
	require.Len(t, balancer["securityGroups"].ArrayValue(), 1)
	require.Equal(t, group, balancer["securityGroups"].ArrayValue()[0].StringValue())

	delete(settings, "clientSecurityGroupIds")
	m, _, err = constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(settings),
	}, false)
	require.NoError(t, err, "Dispatch can own admission on the NLB group when it consumes the broker's outputs")
	require.NotContains(t, brokerConstructChildren(t, m), "agent-secrets-airlock-ingress-0")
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
