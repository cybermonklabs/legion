package aws_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// hashLegacyValue keeps each secret marked while comparing its exact bytes by digest.
func hashLegacyValue(t *testing.T, value resource.PropertyValue) resource.PropertyValue {
	t.Helper()
	switch {
	case value.IsSecret():
		plain := value.SecretValue().Element
		require.True(t, plain.IsString(), "legacy fixture secret is a string")
		digest := sha256.Sum256([]byte(plain.StringValue()))
		return resource.MakeSecret(resource.NewStringProperty(fmt.Sprintf("sha256:%x", digest)))
	case value.IsArray():
		items := make([]resource.PropertyValue, len(value.ArrayValue()))
		for i, item := range value.ArrayValue() {
			items[i] = hashLegacyValue(t, item)
		}
		return resource.NewArrayProperty(items)
	case value.IsObject():
		items := make(resource.PropertyMap, len(value.ObjectValue()))
		for key, item := range value.ObjectValue() {
			items[key] = hashLegacyValue(t, item)
		}
		return resource.NewObjectProperty(items)
	default:
		return value
	}
}

func TestLegacySecretDigestTracksExactBytes(t *testing.T) {
	first := hashLegacyValue(t, resource.MakeSecret(resource.NewStringProperty("abc")))
	require.True(t, first.IsSecret())
	require.Equal(t, "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		first.SecretValue().Element.StringValue())
	second := hashLegacyValue(t, resource.MakeSecret(resource.NewStringProperty("abd")))
	require.NotEqual(t, first.SecretValue().Element.StringValue(), second.SecretValue().Element.StringValue())
}

// legacyValue preserves secret markers in the same representation as the oracle.
func legacyValue(t *testing.T, v resource.PropertyValue) any {
	t.Helper()
	if v.IsSecret() {
		return map[string]any{secretSig: "1b47061264138c4ac30d75fd1eb44270", "value": legacyValue(t, v.SecretValue().Element)}
	}
	if v.IsArray() {
		out := make([]any, 0, len(v.ArrayValue()))
		for _, item := range v.ArrayValue() {
			out = append(out, legacyValue(t, item))
		}
		return out
	}
	if v.IsObject() {
		out := map[string]any{}
		for key, item := range v.ObjectValue() {
			out[string(key)] = legacyValue(t, item)
		}
		return out
	}
	return plainValue(t, "fixture", v)
}

func legacyRegistrations(t *testing.T, children map[string]pulumitest.Registration) map[string]oracleRegistration {
	t.Helper()
	out := make(map[string]oracleRegistration, len(children))
	for name, child := range children {
		rpc := child.RPC
		protect := rpc.GetProtect()
		timeouts := map[string]*string{}
		if ct := rpc.GetCustomTimeouts(); ct != nil {
			for key, value := range map[string]string{"create": ct.GetCreate(), "update": ct.GetUpdate(), "delete": ct.GetDelete()} {
				if value != "" {
					v := value
					timeouts[key] = &v
				}
			}
		}
		out[name] = oracleRegistration{
			Type: child.Type, Inputs: legacyValue(t, resource.NewObjectProperty(child.Inputs)).(map[string]any),
			Protect: &protect, RetainOnDelete: rpc.GetRetainOnDelete(), DeleteBeforeReplace: rpc.GetDeleteBeforeReplace(),
			IgnoreChanges: rpc.GetIgnoreChanges(), ReplaceOnChanges: rpc.GetReplaceOnChanges(),
			CustomTimeouts: timeouts, DependsOn: explicitDependencies(child),
		}
	}
	return out
}

func TestLegacyInputsReproduceMain(t *testing.T) {
	for _, component := range []string{"nats", "listener", "dispatch", "broker"} {
		for _, placement := range []string{"made", "named"} {
			if component == "broker" && placement == "named" {
				continue // the broker's one case is its made store on a tailnet
			}
			t.Run(component+"-"+placement, func(t *testing.T) {
				var children map[string]pulumitest.Registration
				switch component {
				case "nats":
					args := minimalNatsArgs()
					args.EcsExec = true
					if placement == "named" {
						args.VpcId = pulumi.String("vpc-example")
						args.SubnetIds = []pulumi.StringInput{pulumi.String("subnet-a"), pulumi.String("subnet-b")}
						args.ClusterArn = pulumi.String("cluster-example")
						args.IngressFromVpcCidr = true
					}
					_, children = runNats(t, args)
				case "listener":
					args := minimalListenerArgs()
					args.EcsExec, args.AlarmTopicEncryption = true, "none"
					if placement == "named" {
						args.VpcId = pulumi.String("vpc-example")
						args.SubnetIds = []pulumi.StringInput{pulumi.String("subnet-a"), pulumi.String("subnet-b")}
						args.ClusterArn = pulumi.String("cluster-example")
						args.IngressFromVpcCidr = true
					}
					children = runListenerWithRandom(t, args)
				case "dispatch":
					args := minimalDispatchArgs()
					args.Tailnet.DnsName = "dispatch.example.test"
					if placement == "named" {
						args = listenerDispatchArgs()
						args.VpcId = pulumi.String("vpc-example")
						args.SubnetIds = pulumi.ToStringArray([]string{"subnet-a", "subnet-b"})
						args.ClusterArn = pulumi.String("cluster-example")
						args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
							Endpoint: pulumi.String("db.example.test"), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:master"),
							MasterUsername: "postgres", SecurityGroupId: pulumi.String("sg-database"),
						}
					}
					args.EcsExec, args.DatabaseTls, args.DatabaseClientImage = true, "require", "postgres:16.11-alpine"
					off := false
					args.AlarmTopicEncryption, args.RunningTaskAlarm = "none", &off
					if placement == "made" {
						args.DatabaseMasterSecretProtection = "none"
					}
					var err error
					children, err = runDefaultDispatch(t, args)
					require.NoError(t, err)
				case "broker":
					args := minimalBrokerArgs()
					off := false
					args.DatabaseClientImage, args.AlarmTopicEncryption, args.RunningTaskAlarm = "postgres:17.11-alpine", "none", &off
					var err error
					children, err = runDefaultBroker(t, args)
					require.NoError(t, err)
				}
				for name, registration := range children {
					registration.Inputs = hashLegacyValue(t, resource.NewObjectProperty(registration.Inputs)).ObjectValue()
					children[name] = registration
				}
				path := filepath.Join("legacy", component+"-"+placement+".registrations.json")
				if os.Getenv("WRITE_LEGACY_FIXTURES") == "1" {
					data, err := json.MarshalIndent(legacyRegistrations(t, children), "", "  ")
					require.NoError(t, err)
					require.NoError(t, os.MkdirAll(filepath.Join("testdata", "legacy"), 0755))
					file, err := os.OpenFile(filepath.Join("testdata", path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
					require.NoError(t, err, "refusing to overwrite an existing legacy fixture")
					_, err = file.Write(append(data, '\n'))
					require.NoError(t, err)
					require.NoError(t, file.Close())
				}
				want := readOracle(t, path)
				if component == "nats" {
					const name = "example-nats-cloudmap"
					const field = resource.PropertyKey("healthCheckCustomConfig")
					require.Equal(t, cloudMapServiceType, want[name].Type)
					require.Equal(t, map[string]any{"failureThreshold": float64(1)}, want[name].Inputs[string(field)])
					require.Equal(t, cloudMapServiceType, children[name].Type)
					require.Contains(t, children[name].Inputs, field)
					require.Equal(t, resource.NewObjectProperty(resource.PropertyMap{}), children[name].Inputs[field])
					want[name].Inputs[string(field)] = map[string]any{}
				}
				requireRegistrationsEqual(t, want, children)
			})
		}
	}
}
