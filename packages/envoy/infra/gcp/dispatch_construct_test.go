package gcp_test

import (
	"math"
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func dispatchConstructInputs() map[string]property.Value {
	return map[string]property.Value{
		"region":              property.New("us-central1"),
		"hostname":            property.New("example-dispatch"),
		"tailnetDnsName":      property.New("example-tailnet.ts.net"),
		"tags":                property.New(property.NewArray([]property.Value{property.New("tag:example-dispatch")})),
		"envoyImage":          property.New(dispatchEnvoyImage),
		"tailscaleImage":      property.New(dispatchTailscaleImage),
		"cloudSqlProxyImage":  property.New(dispatchProxyImage),
		"frontDoorToolsImage": property.New(dispatchToolsImage),
		"signInClientId":      property.New("example-client-id"),
		"signInDomain":        property.New("example.com"),
		"natsInCluster":       property.New(true),
		"natsReplicas":        property.New(float64(dispatchNatsReplicas)),
		"streamMaxBytes":      property.New(float64(dispatchStreamMaxBytes)),
	}
}

func setConstructApp(inputs map[string]property.Value) {
	inputs["appClientId"] = property.New("example-app-client-id")
	inputs["appId"] = property.New("123456")
	inputs["appPrivateKeySecretName"] = property.New("example-app-key")
	inputs["appPrivateKeySecretKey"] = property.New("private-key.b64")
}

var (
	dispatchConstructGCP       = p.ProviderReference{Urn: resource.URN("urn:pulumi:s::p::" + gcpProviderType + "::gcp-example"), ID: "gcp-example-id"}
	dispatchConstructRandom    = p.ProviderReference{Urn: resource.URN("urn:pulumi:s::p::" + randomProviderType + "::random-example"), ID: "random-example-id"}
	dispatchConstructTailscale = p.ProviderReference{Urn: resource.URN("urn:pulumi:s::p::" + tailscaleProviderType + "::tailscale-example"), ID: "tailscale-example-id"}
)

func dispatchConstructProviders() map[tokens.Package]p.ProviderReference {
	return map[tokens.Package]p.ProviderReference{
		"gcp": dispatchConstructGCP, "random": dispatchConstructRandom, "tailscale": dispatchConstructTailscale,
	}
}

func constructDispatch(t *testing.T, inputs map[string]property.Value, dryRun bool, dependsOn ...resource.URN) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	return constructDispatchWithProviders(t, inputs, dryRun, dispatchConstructProviders(), dependsOn...)
}

func constructDispatchWithProviders(t *testing.T, inputs map[string]property.Value, dryRun bool, providers map[tokens.Package]p.ProviderReference, dependsOn ...resource.URN) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	m := newMocks()
	response, err := pulumitest.Construct(t, m, dispatchType, "example-dispatch", inputs, dryRun, providers, dependsOn...)
	return m, response, err
}

func constructDispatchOnMocks(t *testing.T, m *pulumitest.Mocks, inputs map[string]property.Value) (p.ConstructResponse, error) {
	t.Helper()
	return pulumitest.Construct(t, m, dispatchType, "example-dispatch", inputs, m.Preview, dispatchConstructProviders())
}

// If this test fails because it is brittle, delete it.
func TestConstructTakesDispatchInputsFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["agentSecretsUrl"] = property.New("https://example-broker.internal.example")
	inputs["agentSecretsAudience"] = property.New("example-broker-audience")
	setConstructApp(inputs)
	for key, value := range map[string]property.Value{
		"tailnetAuthKey":     property.New("tskey-auth-example-0123456789").WithSecret(true),
		"natsUrl":            property.New("nats://example-hub.example-tailnet.ts.net:4222"),
		"natsSeedSecret":     property.New("projects/example-project/secrets/example-nats-seed"),
		"signInClientSecret": property.New("example-client-secret").WithSecret(true),
	} {
		inputs[key] = value.WithDependencies([]resource.URN{upstream})
	}
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.NotEmpty(t, m.Registrations())
	url, ok := response.State.GetOk("url")
	require.True(t, ok)
	require.Equal(t, "https://example-dispatch.example-tailnet.ts.net", url.AsString())

	frontDoor := m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch-tailnet").RPC.GetDependencies()
	require.Contains(t, frontDoor, dispatchConstructChildURN("kubernetes:core/v1:ConfigMap", "example-dispatch-serve"), "the front door's Deployment waits for the ConfigMap its pods mount")
	data := normalizedProperty(m.Named(t, "kubernetes:core/v1:ConfigMap", "example-dispatch-serve").Inputs["data"]).(map[string]any)
	require.Equal(t, readGolden(t, "dispatch-serve.golden"), data["serve.json"])
}

func TestConstructRendersTheGitHubLinkSecretReferenceAndCallback(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	setConstructApp(inputs)
	inputs["publicOrigin"] = property.New(dispatchPublicOrigin)
	unset, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.NotContains(t, appEnv(t, unset), "DISPATCH_GITHUB_LINK_CLIENT_SECRET")
	require.NotContains(t, appEnv(t, unset), "DISPATCH_GITHUB_LINK_CALLBACK_URL")

	inputs["githubLinkClientSecretName"] = property.New(dispatchGitHubLinkSecretName)
	inputs["githubLinkClientSecretKey"] = property.New(dispatchGitHubLinkSecretKey)
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	env := appEnv(t, m)
	require.Equal(t, map[string]any{"name": dispatchGitHubLinkSecretName, "key": dispatchGitHubLinkSecretKey}, env["DISPATCH_GITHUB_LINK_CLIENT_SECRET"])
	require.Equal(t, dispatchPublicOrigin+"/auth/github/callback", env["DISPATCH_GITHUB_LINK_CALLBACK_URL"])
	require.NotContains(t, env, "DISPATCH_GITHUB_WEB_ORIGIN")
	require.Equal(t, dispatchSecretData(t, unset), dispatchSecretData(t, m))
	for _, workload := range []string{"example-dispatch-listener", "example-dispatch-tailnet"} {
		require.Equal(t, deploymentPodTemplate(t, unset, workload), deploymentPodTemplate(t, m, workload), workload)
	}
}

func TestConstructTakesADispatchTailnetIdentity(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["tailnetIdentity"] = property.New(property.NewMap(map[string]property.Value{
		"clientId":             property.New(dispatchTailnetClientID),
		"audience":             property.New(dispatchTailnetAudience),
		"googleServiceAccount": property.New(dispatchTailnetGoogleAccount),
	}))
	inputs["natsUrl"] = property.New(inClusterNatsURL)
	inputs["natsSeedSecret"] = property.New("projects/example-project/secrets/example-nats-seed")
	inputs["signInClientSecret"] = property.New("example-client-secret").WithSecret(true)

	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	const frontDoor = "example-dispatch-tailnet"
	require.NotContains(t, registrationNames(registrationsOf(m, "kubernetes:core/v1:Secret")), frontDoor+"-auth-key")
	tailscale := podContainer(t, deploymentPodTemplate(t, m, frontDoor), "tailscale")
	env := frontDoorEnv(t, tailscale)
	require.Equal(t, dispatchTailnetClientID+"?ephemeral=true&preauthorized=true", env["TS_CLIENT_ID"])
	require.Equal(t, dispatchTailnetAudience, env["TS_AUDIENCE"])
	require.NotContains(t, env, "TS_AUTHKEY")
}

func dispatchConstructChildURN(typ, name string) string {
	return "urn:pulumi:stack::project::" + dispatchType + "$" + typ + "::" + name
}

func TestConstructAcceptsUnknownDispatchInputsUnderPreview(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["agentSecretsUrl"] = property.New("https://example-broker.internal.example")
	inputs["agentSecretsAudience"] = property.New("example-broker-audience")
	setConstructApp(inputs)
	for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
		inputs[key] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	}
	_, _, err := constructDispatch(t, inputs, true)
	require.NoError(t, err)
}

func TestConstructRefusesDispatchPlainInputFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["hostname"] = property.New("example-dispatch").WithDependencies([]resource.URN{upstream})
	for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
		inputs[key] = property.New("example").WithDependencies([]resource.URN{upstream})
	}
	m, _, err := constructDispatch(t, inputs, false)
	require.ErrorContains(t, err, "hostname")
	require.Empty(t, m.Types())
}

func TestConstructRefusesDispatchReplicasFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["replicas"] = property.New(3.0).WithDependencies([]resource.URN{upstream})
	for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
		inputs[key] = property.New("example").WithDependencies([]resource.URN{upstream})
	}
	m, _, err := constructDispatch(t, inputs, false)
	require.ErrorContains(t, err, "replicas")
	require.Empty(t, m.Types())
}

func TestConstructRefusesDispatchPprofPortFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	inputs["pprofPort"] = property.New(6060.0).WithDependencies([]resource.URN{upstream})
	for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
		inputs[key] = property.New("example").WithDependencies([]resource.URN{upstream})
	}
	m, _, err := constructDispatch(t, inputs, false)
	require.ErrorContains(t, err, "pprofPort")
	require.Empty(t, m.Types())
}

func TestConstructRefusesDispatchAppResourcesFromAnotherResource(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"appCpu", "appMemory", "proxyCpu", "proxyMemory", "appEphemeralStorage", "proxyEphemeralStorage"} {
		t.Run(input, func(t *testing.T) {
			inputs := dispatchConstructInputs()
			inputs[input] = property.New("2").WithDependencies([]resource.URN{upstream})
			for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
				inputs[key] = property.New("example").WithDependencies([]resource.URN{upstream})
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, input)
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructRefusesDispatchDisruptionInputsFromAnotherResource(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]property.Value{
		"priorityClassName":        property.New("example-priority"),
		"databaseAvailabilityType": property.New("REGIONAL"),
		"frontDoorReplicas":        property.New(3.0),
		"listenerReplicas":         property.New(2.0),
		"appPdbMinAvailable":       property.New(1.0),
		"frontDoorPdbMinAvailable": property.New(1.0),
		"listenerPdbMinAvailable":  property.New(1.0),
	} {
		t.Run(input, func(t *testing.T) {
			inputs := dispatchConstructInputs()
			inputs[input] = value.WithDependencies([]resource.URN{upstream})
			for _, key := range []string{"tailnetAuthKey", "natsUrl", "natsSeedSecret", "signInClientSecret"} {
				inputs[key] = property.New("example").WithDependencies([]resource.URN{upstream})
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, input)
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructRefusesASeedInADispatchInput(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	refused := func(t *testing.T, key string, value property.Value, path string) {
		t.Helper()
		inputs := dispatchConstructInputs()
		inputs["tailnetAuthKey"] = property.New("tskey-auth-example-0123456789").WithSecret(true)
		inputs["natsUrl"] = property.New("nats://example-hub.example-tailnet.ts.net:4222")
		inputs["natsSeedSecret"] = property.New("projects/example-project/secrets/example-nats-seed")
		inputs["agentSecretsUrl"] = property.New("https://example-broker.internal.example")
		inputs["agentSecretsAudience"] = property.New("example-broker-audience")
		setConstructApp(inputs)
		inputs["signInClientSecret"] = property.New("example-client-secret").WithSecret(true)
		inputs[key] = value
		m, _, err := constructDispatch(t, inputs, false)
		require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+path+" holds an nkey seed (not echoed)")
		require.NotContains(t, strings.ToUpper(err.Error()), seed)
		for _, r := range m.Registrations() {
			for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
				require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
			}
		}
	}
	for _, row := range []struct {
		name, input string
		value       property.Value
	}{
		{"a seed inside the tailnet auth key", "tailnetAuthKey", property.New("tskey-auth-" + seed).WithSecret(true)},
		{"a lowercase seed as the sign-in client secret", "signInClientSecret", property.New(strings.ToLower(seed)).WithSecret(true)},
		{"a seed inside the NATS seed secret id", "natsSeedSecret", property.New("projects/example-project/secrets/" + seed)},
		{"a seed inside the existing database instance's name", "existingDatabaseInstance", property.New("example-project:us-central1:" + seed)},
	} {
		t.Run(row.name, func(t *testing.T) {
			refused(t, row.input, row.value.WithDependencies([]resource.URN{upstream}), row.input)
		})
	}
	for input, value := range map[string]string{
		"githubReadBrokerProfile":          seed,
		"githubReadRepository":             "example/" + seed,
		"githubReadBrokerService":          seed,
		"mergeWindowContentsBrokerProfile": seed,
	} {
		t.Run(input, func(t *testing.T) { refused(t, input, property.New(value), input) })
	}
	lower := strings.ToLower(seed)
	for _, row := range []struct {
		name, input, path string
		value             property.Value
	}{
		{"a seed inside a served address", "servedOrigins", "servedOrigins[1]", stringArray("https://b.example.com", "https://"+lower+".example.com")},
		{"a seed inside a former address", "formerOrigins", "formerOrigins[0]", stringArray("https://" + lower + ".example.test")},
	} {
		t.Run(row.name, func(t *testing.T) {
			refused(t, row.input, row.value, row.path)
		})
	}
}

func TestConstructOrdersTheDatabaseInstanceAfterDatabaseWaitsFor(t *testing.T) {
	t.Parallel()
	instance := func(t *testing.T, m *pulumitest.Mocks) pulumitest.Registration {
		t.Helper()
		return m.Named(t, "gcp:sql/databaseInstance:DatabaseInstance", "example-dispatch")
	}
	t.Run("set", func(t *testing.T) {
		inputs := dispatchConstructBaseInputs()
		inputs["databaseWaitsFor"] = property.New("example-tailnet-device-deleted").WithDependencies([]resource.URN{upstream})
		m, _, err := constructDispatch(t, inputs, false)
		require.NoError(t, err)

		require.Contains(t, instance(t, m).RPC.GetDependencies(), string(upstream),
			"the instance's update follows the resource the value came from")
		for input, deps := range instance(t, m).RPC.GetPropertyDependencies() {
			require.NotContains(t, deps.GetUrns(), string(upstream), "the value itself reaches no input of the instance: %s", input)
		}
	})
	t.Run("unset", func(t *testing.T) {
		m, _, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
		require.NoError(t, err)

		require.NotContains(t, instance(t, m).RPC.GetDependencies(), string(upstream),
			"with the input unset the instance waits for nothing of the consumer's")
	})
}

func TestConstructTakesAnExistingDatabaseInstanceFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName).WithDependencies([]resource.URN{upstream})
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	require.Zero(t, countRegistrations(m, sqlInstanceType), "no DatabaseInstance registers while one is named")
	output, ok := response.State.GetOk("databaseInstance")
	require.True(t, ok, "databaseInstance is in the state")
	require.True(t, output.IsString(), "databaseInstance is a known string, not %s", output)
	require.Equal(t, replicaConnectionName, output.AsString())
	require.Contains(t, m.Named(t, deploymentType, "example-dispatch").RPC.GetDependencies(), string(upstream),
		"the app's Deployment, whose proxy connects to the instance, waits for the resource its name came from")

	preview := newMocks()
	preview.Preview = true
	inputs = dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, err = constructDispatchOnMocks(t, preview, inputs)
	require.NoError(t, err)
}

func TestConstructTakesADatabasePasswordFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
	inputs["databaseName"] = property.New(exampleDatabaseName)
	inputs["databaseUser"] = property.New(exampleDatabaseUser)
	inputs["databasePassword"] = property.New(exampleDatabasePassword).WithSecret(true).WithDependencies([]resource.URN{upstream})
	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)

	require.Equal(t, databaseConnection{
		user: exampleDatabaseUser, password: exampleDatabasePassword, host: "127.0.0.1", port: 5432, database: exampleDatabaseName,
	}, dispatchDatabaseConfig(t, m))
	secret := m.Named(t, "kubernetes:core/v1:Secret", "example-dispatch-dispatch")
	require.Contains(t, secret.RPC.GetDependencies(), string(upstream),
		"the Secret holding DATABASE_URL waits for the resource the password came from")
	require.True(t, slices.ContainsFunc(allStrings(resource.NewProperty(secret.Inputs)), func(s string) bool {
		return strings.Contains(s, exampleDatabasePassword)
	}), "the Secret holds the password")
	for _, r := range m.Registrations() {
		for _, s := range plainStrings(resource.NewProperty(r.Inputs)) {
			require.NotContains(t, s, exampleDatabasePassword, "%s %s holds the password outside a secret", r.Type, r.Name)
		}
	}
	for _, s := range plainStrings(resource.NewProperty(resource.ToResourcePropertyMap(response.State))) {
		require.NotContains(t, s, exampleDatabasePassword, "an output holds the password outside a secret")
	}

	preview := newMocks()
	preview.Preview = true
	inputs = dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
	inputs["databasePassword"] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	_, err = constructDispatchOnMocks(t, preview, inputs)
	require.NoError(t, err)
}

func TestConstructRefusesASeedInTheDatabasePassword(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	inputs := dispatchConstructBaseInputs()
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
	inputs["databasePassword"] = property.New(strings.ToLower(seed)).WithSecret(true).WithDependencies([]resource.URN{upstream})
	m, _, err := constructDispatch(t, inputs, false)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: databasePassword holds an nkey seed (not echoed)")
	require.NotContains(t, strings.ToUpper(err.Error()), seed)
	for _, r := range m.Registrations() {
		for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
			require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
		}
	}
}

func TestConstructRefusesTheDatabaseNamesAndTheNetworkFromAnotherResource(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]string{
		"existingNetwork": exampleExistingNetwork,
		"databaseName":    exampleDatabaseName,
		"databaseUser":    exampleDatabaseUser,
	} {
		t.Run(input, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
			inputs[input] = property.New(value).WithDependencies([]resource.URN{upstream})
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, input)
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructKeepsTheClusterAndDatabaseOnTheAdoptedNetwork(t *testing.T) {
	t.Parallel()
	const subnet = "projects/example-project/regions/us-central1/subnetworks/example-shared-subnet"
	inputs := dispatchConstructBaseInputs()
	original, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)

	inputs["adoptedNetwork"] = property.New(property.NewMap(map[string]property.Value{
		"network":    property.New(exampleExistingNetworkPath),
		"subnetwork": property.New(subnet),
	}))
	adopted, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	for _, typ := range []string{networkType, subnetworkType, routerType, routerNatType, globalAddressType, connectionType} {
		require.Contains(t, original.Types(), typ)
		require.NotContains(t, adopted.Types(), typ)
	}
	for _, typ := range []string{clusterType, sqlInstanceType, sqlDatabaseType, sqlUserType} {
		before := original.Named(t, typ, "example-dispatch")
		after := adopted.Named(t, typ, "example-dispatch")
		require.NotNil(t, before.RPC)
		require.NotNil(t, after.RPC)
		require.Equal(t, before.RPC.GetParent(), after.RPC.GetParent(), typ)
		require.Equal(t, before.RPC.GetProvider(), after.RPC.GetProvider(), typ)
	}
	cluster := adopted.Named(t, clusterType, "example-dispatch")
	require.Equal(t, exampleExistingNetworkPath, cluster.Inputs["network"].StringValue())
	require.Equal(t, subnet, cluster.Inputs["subnetwork"].StringValue())
	instance := adopted.Named(t, sqlInstanceType, "example-dispatch")
	ipConfig := instance.Inputs["settings"].ObjectValue()["ipConfiguration"].ObjectValue()
	require.Equal(t, exampleExistingNetworkPath, ipConfig["privateNetwork"].StringValue())
}

func TestConstructUsesTheLegacyExistingNetworkInputs(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["existingNetwork"] = property.New(exampleExistingNetworkPath)
	inputs["existingCluster"] = property.New(property.NewMap(map[string]property.Value{
		"name": property.New("example-existing"), "location": property.New("us-central1"),
	}))
	inputs["existingDatabaseInstance"] = property.New(replicaConnectionName)
	m := existingNetworkMocks(exampleExistingNetworkPath)
	_, err := pulumitest.Construct(t, m, dispatchType, "example-dispatch", inputs, false, dispatchConstructProviders())
	require.NoError(t, err)
	for _, typ := range []string{networkType, subnetworkType, routerType, routerNatType, globalAddressType, connectionType, clusterType, sqlInstanceType, sqlDatabaseType, sqlUserType} {
		require.NotContains(t, m.Types(), typ)
	}
	require.Equal(t, replicaConnectionName, proxyConnectionName(t, m))
}

func TestConstructRefusesInvalidAdoptedNetworkPaths(t *testing.T) {
	t.Parallel()
	const subnet = "projects/example-project/regions/us-central1/subnetworks/example-shared-subnet"
	for _, row := range []struct{ input, network, subnetwork string }{
		{"network", exampleExistingNetwork, subnet},
		{"subnetwork", exampleExistingNetworkPath, ""},
		{"subnetwork", exampleExistingNetworkPath, strings.Replace(subnet, "us-central1", "us-west1", 1)},
		{"subnetwork", exampleExistingNetworkPath, strings.Replace(subnet, "example-project", "another-project", 1)},
	} {
		inputs := dispatchConstructBaseInputs()
		inputs["adoptedNetwork"] = property.New(property.NewMap(map[string]property.Value{
			"network": property.New(row.network), "subnetwork": property.New(row.subnetwork),
		}))
		m, _, err := constructDispatch(t, inputs, false)
		require.ErrorContains(t, err, "adoptedNetwork."+row.input)
		require.Empty(t, m.Types())
	}
}

func TestConstructRefusesAdoptedNetworkWithOtherNetworkInputs(t *testing.T) {
	t.Parallel()
	for input, value := range map[string]property.Value{
		"existingNetwork": property.New(exampleExistingNetworkPath),
		"existingCluster": property.New(property.NewMap(map[string]property.Value{
			"name": property.New("example-existing"), "location": property.New("us-central1"),
		})),
		"existingDatabaseInstance": property.New(replicaConnectionName),
		"regionalNetwork":          property.New(true),
	} {
		t.Run(input, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["adoptedNetwork"] = property.New(property.NewMap(map[string]property.Value{
				"network":    property.New(exampleExistingNetworkPath),
				"subnetwork": property.New("projects/example-project/regions/us-central1/subnetworks/example-shared-subnet"),
			}))
			inputs[input] = value
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "adoptedNetwork")
			require.Empty(t, m.Types())
		})
	}
}

func dispatchConstructBaseInputs() map[string]property.Value {
	inputs := dispatchConstructInputs()
	inputs["tailnetAuthKey"] = property.New("tskey-auth-example-0123456789").WithSecret(true)
	inputs["natsUrl"] = property.New("nats://example-hub.example-tailnet.ts.net:4222")
	inputs["natsSeedSecret"] = property.New("projects/example-project/secrets/example-nats-seed")
	inputs["signInClientSecret"] = property.New("example-client-secret").WithSecret(true)
	return inputs
}

var azureConstructForms = []struct {
	name   string
	inputs map[string]string
}{
	{"key", map[string]string{"azureEmbedEndpoint": azureEmbedEndpoint, "azureEmbedKeySecret": azureEmbedKeySecret}},
	{"federation", map[string]string{"azureEmbedEndpoint": azureEmbedEndpoint, "azureEmbedDeployment": "example-embed-deployment", "azureTenantId": azureTenantID, "azureClientId": azureClientID}},
}

func appEnv(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, "example-dispatch"), "envoy-dispatch"))
}

func listenerEnv(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, "example-dispatch-listener"), "envoy-listener"))
}

func TestConstructTakesAzureInputsFromAnotherResource(t *testing.T) {
	t.Parallel()
	for _, form := range azureConstructForms {
		t.Run(form.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["azureEmbedTokensPerMinute"] = property.New(300000.0)
			for key, value := range form.inputs {
				inputs[key] = property.New(value).WithDependencies([]resource.URN{upstream})
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "azure", env["DISPATCH_EMBEDDER"])
			require.Equal(t, azureEmbedEndpoint, env["DISPATCH_AZURE_EMBED_ENDPOINT"])
			require.Equal(t, "300000", env["DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"])
			if form.name == "key" {
				require.Equal(t, "/var/run/secrets/azure-embed/key", env["DISPATCH_AZURE_EMBED_KEY_FILE"])
				require.Equal(t, azureEmbedKeySecret, m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", "example-dispatch-azure-embed-key-accessor").Inputs.Mappable()["secretId"])
				return
			}
			require.Equal(t, "example-embed-deployment", env["DISPATCH_AZURE_EMBED_DEPLOYMENT"])
			require.Equal(t, azureTenantID, env["DISPATCH_AZURE_TENANT_ID"])
			require.Equal(t, azureClientID, env["DISPATCH_AZURE_CLIENT_ID"])
			require.Equal(t, "/var/run/secrets/azure-federation/token", env["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"])
		})
	}
}

// The hedge deployment, the keep-warm's interval and the keep-warm's deployment each render on the
// app's envoy-dispatch container only when set. The two deployments are Inputs, here another
// resource's outputs, rendered as they resolve; the interval is plain, rendered as written, 0 among
// the values Dispatch takes. Unset, none of the three renders, so the pod is the one the component
// rendered before them.
func TestConstructRendersTheHedgeAndTheKeepWarmOnlyWhenSet(t *testing.T) {
	t.Parallel()
	federation := func() map[string]property.Value {
		inputs := dispatchConstructBaseInputs()
		inputs["azureEmbedTokensPerMinute"] = property.New(300000.0)
		for _, form := range azureConstructForms {
			if form.name == "federation" {
				for key, value := range form.inputs {
					inputs[key] = property.New(value)
				}
			}
		}
		return inputs
	}
	for _, interval := range []string{"45s", "1s", "0"} {
		t.Run("set_"+interval, func(t *testing.T) {
			inputs := federation()
			inputs["azureEmbedHedgeDeployment"] = property.New("example-hedge-deployment").WithDependencies([]resource.URN{upstream})
			inputs["azureEmbedKeepWarmInterval"] = property.New(interval)
			inputs["azureEmbedKeepWarmDeployment"] = property.New("example-hedge-deployment").WithDependencies([]resource.URN{upstream})
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "example-embed-deployment", env["DISPATCH_AZURE_EMBED_DEPLOYMENT"])
			require.Equal(t, "example-hedge-deployment", env["DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT"])
			require.Equal(t, interval, env["DISPATCH_EMBED_KEEP_WARM_INTERVAL"])
			require.Equal(t, "example-hedge-deployment", env["DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"])
		})
	}
	t.Run("unset", func(t *testing.T) {
		m, _, err := constructDispatch(t, federation(), false)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, "example-embed-deployment", env["DISPATCH_AZURE_EMBED_DEPLOYMENT"])
		for _, name := range []string{"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT", "DISPATCH_EMBED_KEEP_WARM_INTERVAL", "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT"} {
			require.NotContains(t, env, name)
		}
	})
}

func TestConstructTakesRerankerInputsFromAnotherResource(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	plain, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	plainEnv := appEnv(t, plain)
	for _, key := range []string{"DISPATCH_RERANKER", "DISPATCH_AZURE_RERANK_ENDPOINT", "DISPATCH_AZURE_RERANK_DEPLOYMENT", "DISPATCH_RERANK_TIMEOUT", "DISPATCH_RERANK_EVERY_SEARCH"} {
		require.NotContains(t, plainEnv, key)
	}
	require.NotContains(t, appEnv(t, plain), "DISPATCH_AZURE_FEDERATED_TOKEN_FILE")

	for key, value := range map[string]string{
		"azureRerankEndpoint": "https://rerank.example.com", "azureRerankDeployment": "example-rerank",
		"azureTenantId": azureTenantID, "azureClientId": azureClientID,
	} {
		inputs[key] = property.New(value).WithDependencies([]resource.URN{upstream})
	}
	inputs["rerankTimeout"] = property.New("500ms")
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	env := appEnv(t, m)
	require.Equal(t, "azure", env["DISPATCH_RERANKER"])
	require.Equal(t, "https://rerank.example.com", env["DISPATCH_AZURE_RERANK_ENDPOINT"])
	require.Equal(t, "example-rerank", env["DISPATCH_AZURE_RERANK_DEPLOYMENT"])
	require.Equal(t, "500ms", env["DISPATCH_RERANK_TIMEOUT"])
	require.NotContains(t, env, "DISPATCH_RERANK_EVERY_SEARCH")
	require.Equal(t, "/var/run/secrets/azure-federation/token", env["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"])
	require.NotContains(t, env, "DISPATCH_AZURE_EMBED_KEY_FILE")
	require.NotContains(t, env, "DISPATCH_EMBEDDER")

	preview := newMocks()
	preview.Preview = true
	for _, key := range []string{"azureRerankEndpoint", "azureRerankDeployment"} {
		inputs[key] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
	}
	_, err = constructDispatchOnMocks(t, preview, inputs)
	require.NoError(t, err)
	previewEnv := appEnv(t, preview)
	require.Equal(t, "<unknown>", previewEnv["DISPATCH_AZURE_RERANK_ENDPOINT"])
	require.Equal(t, "<unknown>", previewEnv["DISPATCH_AZURE_RERANK_DEPLOYMENT"])
}

func TestRerankEverySearchRendersOnOrOff(t *testing.T) {
	t.Parallel()
	for value, want := range map[bool]string{true: "on", false: "off"} {
		args := dispatchArgs()
		setAzureSignIn(args)
		args.AzureRerankEndpoint = pulumi.String("https://rerank.example.com")
		args.AzureRerankDeployment = pulumi.String("example-rerank")
		args.RerankTimeout = pulumi.StringRef("1s")
		args.RerankEverySearch = pulumi.BoolRef(value)
		m, err := runDispatch(t, args, true)
		require.NoError(t, err)
		env := appEnv(t, m)
		require.Equal(t, want, env["DISPATCH_RERANK_EVERY_SEARCH"], "rerankEverySearch %t", value)
		require.Equal(t, "azure", env["DISPATCH_RERANKER"])
	}
}

func TestConstructAcceptsUnknownAzureInputsUnderPreview(t *testing.T) {
	t.Parallel()
	for _, form := range azureConstructForms {
		t.Run(form.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["azureEmbedTokensPerMinute"] = property.New(300000.0)
			for key := range form.inputs {
				inputs[key] = property.New(property.Computed).WithDependencies([]resource.URN{upstream})
			}
			m, _, err := constructDispatch(t, inputs, true)
			require.NoError(t, err)
			env := appEnv(t, m)
			require.Equal(t, "azure", env["DISPATCH_EMBEDDER"])
			require.Equal(t, "<unknown>", env["DISPATCH_AZURE_EMBED_ENDPOINT"])
			if form.name == "key" {
				m.Named(t, "gcp:secretmanager/secretIamMember:SecretIamMember", "example-dispatch-azure-embed-key-accessor")
				return
			}
			require.Equal(t, "<unknown>", env["DISPATCH_AZURE_TENANT_ID"])
			require.Equal(t, "<unknown>", env["DISPATCH_AZURE_CLIENT_ID"])
		})
	}
}

func TestConstructRefusesAnAzureMisconfigurationBeforeRegistering(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["azureEmbedEndpoint"] = property.New(azureEmbedEndpoint).WithDependencies([]resource.URN{upstream})
	inputs["azureTenantId"] = property.New(azureTenantID).WithDependencies([]resource.URN{upstream})
	inputs["azureEmbedTokensPerMinute"] = property.New(300000.0)
	m, _, err := constructDispatch(t, inputs, false)
	require.ErrorContains(t, err, "azureClientId is required when azureTenantId is set")
	require.Empty(t, m.Types())
}

func TestConstructRefusesASeedInAnAzureInput(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	lower := strings.ToLower(seed)
	for _, row := range []struct {
		name, form, input, value string
	}{
		{"a seed inside the Azure endpoint", "key", "azureEmbedEndpoint", "https://" + lower + ".services.ai.azure.com/models"},
		{"a seed as the Azure deployment", "federation", "azureEmbedDeployment", seed},
		{"a seed as the Azure hedge deployment", "federation", "azureEmbedHedgeDeployment", seed},
		{"a seed as the Azure keep-warm deployment", "federation", "azureEmbedKeepWarmDeployment", lower},
		{"a seed inside the Azure key secret id", "key", "azureEmbedKeySecret", "projects/example-project/secrets/" + seed},
		{"a seed as the Azure tenant", "federation", "azureTenantId", seed},
		{"a seed as the Azure client", "federation", "azureClientId", lower},
		{"a seed inside the rerank endpoint", "federation", "azureRerankEndpoint", "https://" + lower + ".services.ai.azure.com"},
		{"a seed as the rerank deployment", "federation", "azureRerankDeployment", seed},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["azureEmbedTokensPerMinute"] = property.New(300000.0)
			for _, form := range azureConstructForms {
				if form.name == row.form {
					for key, value := range form.inputs {
						inputs[key] = property.New(value)
					}
				}
			}
			if row.form == "federation" {
				inputs["azureRerankEndpoint"] = property.New("https://rerank.example.com")
				inputs["azureRerankDeployment"] = property.New("example-rerank")
				inputs["rerankTimeout"] = property.New("500ms")
			}
			inputs[row.input] = property.New(row.value).WithDependencies([]resource.URN{upstream})
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.input+" holds an nkey seed (not echoed)")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			for _, r := range m.Registrations() {
				for _, s := range allStrings(resource.NewProperty(r.Inputs)) {
					require.NotContains(t, strings.ToUpper(s), seed, "%s %s holds the seed", r.Type, r.Name)
				}
			}
		})
	}
}

func TestConstructRendersTheOwnerProxyLedgerSetting(t *testing.T) {
	t.Parallel()
	const setting = "DISPATCH_OWNER_PROXY_LEDGERS"
	const ledgers = "alice=dispatch://ACME bob=dispatch://ACME-1/artifact/proxy-record"
	for _, row := range []struct {
		name       string
		splitRoles bool
	}{
		{"single app", false},
		{"separate API, worker, and migration workloads", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.splitRoles {
				inputs["migrateStep"] = property.New(true)
				inputs["roles"] = property.New(property.NewArray([]property.Value{
					prodRenderObject(map[string]property.Value{
						"name": property.New("example-dispatch"), "roles": prodRenderStrings("api", "rooms"), "replicas": prodRenderInt(2),
					}),
					prodRenderObject(map[string]property.Value{
						"name": property.New("example-dispatch-worker"), "roles": prodRenderStrings("worker"), "replicas": prodRenderInt(1),
					}),
				}))
			}
			unset, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), setting)

			inputs["ownerProxyLedgers"] = property.New(ledgers)
			configured, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			require.Equal(t, ledgers, appEnv(t, configured)[setting])
			requireOnlyTheAppEnvDiffers(t, unset, configured, setting)
		})
	}
}

func TestDispatchPreviewRefusesMalformedOwnerProxyLedgers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, value string
	}{
		{"non-Dispatch address", "alice=https://example.com/invalid-ledger"},
		{"duplicate owner", "Alice=dispatch://ACME alice=dispatch://OTHER"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["ownerProxyLedgers"] = property.New(row.value)
			m, _, err := constructDispatch(t, inputs, true)
			require.ErrorContains(t, err, "ownerProxyLedgers")
			require.NotContains(t, err.Error(), row.value)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestConstructOutputsTheServiceAccountIssuerAndSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, namespace, subject string
	}{
		{"the default namespace", "", "system:serviceaccount:dispatch:example-dispatch"},
		{"a namespace given", "example-namespace", "system:serviceaccount:example-namespace:example-dispatch"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.namespace != "" {
				inputs["namespace"] = property.New(row.namespace)
			}
			m, response, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			issuer, ok := response.State.GetOk("serviceAccountIssuer")
			require.True(t, ok)
			require.False(t, issuer.Secret())
			require.Equal(t, azureIssuer, issuer.AsString())
			subject, ok := response.State.GetOk("serviceAccountSubject")
			require.True(t, ok)
			require.False(t, subject.Secret())
			require.Equal(t, row.subject, subject.AsString())

			pod := deploymentPodTemplate(t, m, "example-dispatch")["spec"].(map[string]any)
			require.Equal(t, "example-dispatch", pod["serviceAccountName"], "the subject names the app's own ServiceAccount")
			listener := deploymentPodTemplate(t, m, "example-dispatch-listener")["spec"].(map[string]any)
			require.Equal(t, "example-dispatch-listener", listener["serviceAccountName"], "the listener runs as an account the subject does not name")
			frontDoor := deploymentPodTemplate(t, m, "example-dispatch-tailnet")["spec"].(map[string]any)
			require.Equal(t, "example-dispatch-tailnet", frontDoor["serviceAccountName"], "the front door runs as an account the subject does not name")
		})
	}
}

func TestConstructOutputsTheServiceAccountUid(t *testing.T) {
	t.Parallel()
	m, response, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
	require.NoError(t, err)
	uid, ok := response.State.GetOk("serviceAccountUid")
	require.True(t, ok, "serviceAccountUid is in the state")
	require.False(t, uid.Secret())
	require.Equal(t, mockServiceAccountUID("example-dispatch"), uid.AsString(),
		"serviceAccountUid is the uid of ServiceAccount example-dispatch, the one the app's pods run as")
	pod := deploymentPodTemplate(t, m, "example-dispatch")["spec"].(map[string]any)
	require.Equal(t, "example-dispatch", pod["serviceAccountName"])
}

// If this test fails because it is brittle, delete it.
func TestConstructRefusesAFractionalDispatchInteger(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"replicas", "pprofPort", "azureEmbedTokensPerMinute", "preStopSeconds", "terminationGracePeriodSeconds"} {
		for _, row := range []struct {
			value property.Value
			want  string
		}{
			{property.New(2.5), input + " 2.5 must be a whole number"},
			{property.New(-0.5), input + " -0.5 must be a whole number"},
			{property.New(1e19), input + " 1e+19 is outside the 64-bit integer range"},
			{property.New(math.Inf(1)), input + " +Inf is outside the 64-bit integer range"},
			{property.New(2.5).WithSecret(true), input + " must be a whole number within the 64-bit integer range (not echoed, as it is secret)"},
		} {
			t.Run(row.want, func(t *testing.T) {
				inputs := dispatchConstructBaseInputs()
				inputs[input] = row.value
				m, _, err := constructDispatch(t, inputs, false)
				require.EqualError(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
				require.Empty(t, m.Types())
			})
		}
	}
}

func TestConstructTakesAWholeDispatchIntegerSentAsAFloat(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["replicas"] = property.New(3.0)
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	spec := m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch").Inputs.Mappable()["spec"].(map[string]any)
	require.EqualValues(t, 3, spec["replicas"])
}

func constructDispatchClusterOnly(t *testing.T, dryRun bool) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	return constructDispatchWithProviders(t, map[string]property.Value{
		"clusterOnly": property.New(true),
		"region":      property.New("us-central1"),
		"hostname":    property.New("example-dispatch"),
	}, dryRun, map[tokens.Package]p.ProviderReference{"gcp": dispatchConstructGCP})
}

func TestConstructOutputsTheClusterOnlyState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		dryRun bool
	}{{"an update", false}, {"a preview", true}} {
		t.Run(row.name, func(t *testing.T) {
			_, response, err := constructDispatchClusterOnly(t, row.dryRun)
			require.NoError(t, err)
			for output, want := range map[string]string{
				"clusterName":               "example-dispatch",
				"serviceAccountIssuer":      azureIssuer,
				"kubeconfig":                gcp.DispatchKubeconfig("example-endpoint", "ZXhhbXBsZS1jYQ==", "example-dispatch"),
				"url":                       "",
				"databaseInstance":          "",
				"principal":                 "",
				"agentToken":                "",
				"serviceAccountSubject":     "",
				"serviceAccountUid":         "",
				"listenerServiceAccountUid": "",
			} {
				value, ok := response.State.GetOk(output)
				require.True(t, ok, "%s is in the state", output)
				require.True(t, value.IsString(), "%s is a known string, not %s", output, value)
				require.Equal(t, want, value.AsString(), output)
			}
		})
	}
}

func TestConstructRefusesADispatchInputWithClusterOnly(t *testing.T) {
	t.Parallel()
	m, _, err := constructDispatch(t, map[string]property.Value{
		"clusterOnly": property.New(true),
		"region":      property.New("us-central1"),
		"hostname":    property.New("example-dispatch"),
		"natsUrl":     property.New("nats://example-hub.example-tailnet.ts.net:4222"),
	}, false)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: natsUrl configures Dispatch, "+
		"which clusterOnly does not build: unset it, or unset clusterOnly")
	require.Empty(t, m.Types())
}

func TestConstructTakesAnExistingCluster(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		preview bool
	}{{"an update", false}, {"a preview", true}} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["existingCluster"] = existingClusterConstructInput()
			m := newMocks()
			m.Preview = row.preview
			response, err := constructDispatchOnMocks(t, m, inputs)
			require.NoError(t, err)
			require.Zero(t, countRegistrations(m, clusterType), "no Cluster registers while one is named")
			for output, want := range map[string]string{
				"clusterName":          "example-existing",
				"kubeconfig":           existingClusterKubeconfig(),
				"serviceAccountIssuer": existingClusterIssuer,
			} {
				value, ok := response.State.GetOk(output)
				require.True(t, ok, "%s is in the state", output)
				require.True(t, value.IsString(), "%s is a known string, not %s", output, value)
				require.Equal(t, want, value.AsString(), output)
			}
			for _, output := range []string{"url", "databaseInstance", "principal", "agentToken", "serviceAccountSubject", "serviceAccountUid", "listenerServiceAccountUid"} {
				_, ok := response.State.GetOk(output)
				require.True(t, ok, "%s is in the state", output)
			}
			if !row.preview {
				principal, ok := response.State.GetOk("principal")
				require.True(t, ok)
				require.Equal(t, existingClusterPrincipal, principal.AsString(), "the principal output is the one the component's own cluster gives")
			}
		})
	}
}

func TestConstructRefusesAnExistingClusterFromAnotherResource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		value property.Value
	}{
		{"the whole object", existingClusterConstructInput().WithDependencies([]resource.URN{upstream})},
		{"only its name", property.New(property.NewMap(map[string]property.Value{
			"name":     property.New("example-existing").WithDependencies([]resource.URN{upstream}),
			"location": property.New("us-central1"),
		}))},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["existingCluster"] = row.value
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "existingCluster")
			require.Empty(t, m.Types())
		})
	}
}

func TestConstructDispatchSandbox(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructInputs()
	for _, group := range [][]dispatchInput{dispatchSandboxTailnetGroup, dispatchSandboxSignInGroup} {
		for _, in := range group {
			delete(inputs, in.input)
		}
	}
	inputs["allowedNamespaces"] = property.New(property.NewArray([]property.Value{property.New("legion")}))
	inputs["natsUrl"] = property.New(inClusterNatsURL)
	inputs["natsSeedSecret"] = property.New("projects/example-project/secrets/example-nats-seed")

	m, response, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	url, ok := response.State.GetOk("url")
	require.True(t, ok)
	require.Equal(t, dispatchSandboxURL, url.AsString())
	for _, registration := range m.Registrations() {
		require.NotContains(t, dispatchSandboxFrontDoor, registration.Type+" "+registration.Name, "a front door's resource registered")
	}
}
