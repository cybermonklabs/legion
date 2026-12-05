package provider_test

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	pproperty "github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/internal/testnats"
)

// schemaJSON serves the plugin in process and returns the schema it answers GetSchema with.
func schemaJSON(t *testing.T) string {
	t.Helper()
	prov, err := provider.New()
	require.NoError(t, err)
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"),
		integration.WithProvider(prov))
	require.NoError(t, err)
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	require.NoError(t, err)
	return resp.Schema
}

type property struct {
	Type   string `json:"type"`
	Secret bool   `json:"secret"`
	Plain  bool   `json:"plain"`
	Ref    string `json:"$ref"`
	Items  struct {
		Type string `json:"type"`
		Ref  string `json:"$ref"`
	} `json:"items"`
}

// schema is the part of the plugin's schema the tests read.
type schema struct {
	PluginDownloadURL string `json:"pluginDownloadURL"`
	Language          struct {
		Go struct {
			ImportBasePath string `json:"importBasePath"`
		} `json:"go"`
	} `json:"language"`
	Resources map[string]struct {
		IsComponent     bool                `json:"isComponent"`
		InputProperties map[string]property `json:"inputProperties"`
		RequiredInputs  []string            `json:"requiredInputs"`
		Properties      map[string]property `json:"properties"`
		Required        []string            `json:"required"`
	} `json:"resources"`
	Types map[string]struct {
		Properties map[string]property `json:"properties"`
		Required   []string            `json:"required"`
	} `json:"types"`
}

// servedSchema is schemaJSON decoded.
func servedSchema(t *testing.T) schema {
	t.Helper()
	var s schema
	require.NoError(t, json.Unmarshal([]byte(schemaJSON(t)), &s))
	return s
}

func TestSchemaNamesTheReleaseDownloadURLAndTheGoImportPath(t *testing.T) {
	s := servedSchema(t)
	require.Equal(t, "https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}", s.PluginDownloadURL)
	require.Equal(t, "github.com/sjawhar/envoy/infra/sdk/go/envoyinfra", s.Language.Go.ImportBasePath)
}

// The schema's types are exactly the components' own, and the rules and the authorization callout
// every NATS component shares under nats, which names no cloud.
func TestSchemaTypes(t *testing.T) {
	s := servedSchema(t)
	require.ElementsMatch(t, []string{
		"envoy-infra:host:Watchdog", "envoy-infra:host:Adopt",
		"envoy-infra:aws:Authorization", "envoy-infra:aws:User", "envoy-infra:nats:Rules", "envoy-infra:nats:AuthCallout",
		"envoy-infra:gcp:NatsUser", "envoy-infra:gcp:Permissions", "envoy-infra:gcp:HubListener", "envoy-infra:gcp:SessionUser",
		"envoy-infra:gcp:ClusteredHubTailnet", "envoy-infra:gcp:ClusteredHubListener", "envoy-infra:gcp:ClusteredHubRouteAuthorization",
		"envoy-infra:gcp:TailnetIdentity",
		"envoy-infra:gcp:DispatchCluster",
	}, slices.Collect(maps.Keys(s.Types)))
	// One callout type for every NATS component, the AWS one's authorization and the hubs', so a
	// consumer running both writes it alike; core refuses a callout without its issuer, its xkey or
	// its service user, so the schema requires all three.
	callout := s.Types["envoy-infra:nats:AuthCallout"]
	require.ElementsMatch(t, []string{"issuer", "xkey", "serviceUser"}, slices.Collect(maps.Keys(callout.Properties)))
	require.ElementsMatch(t, []string{"issuer", "xkey", "serviceUser"}, callout.Required)
}

func TestSchemaServesTheListenerComponentWithASecretSeed(t *testing.T) {
	listener, ok := servedSchema(t).Resources["envoy-infra:host:Listener"]
	require.True(t, ok, "the schema lists envoy-infra:host:Listener")
	require.True(t, listener.IsComponent)
	// The whole input set is pinned with each input's secret flag, as the hubs' are, so an input
	// cannot reach the schema without this test deciding whether it holds a secret: one that does
	// and lacks `provider:"secret"` is stored in plain text in state and preview output.
	require.ElementsMatch(t, []string{
		"adopt", "containerName", "image", "machineId", "natsUrls", "port", "seed", "senderMessageBurst",
		"senderMessagesPerMinute", "waitForHealthy", "watchdog",
	}, slices.Collect(maps.Keys(listener.InputProperties)))
	for name, in := range listener.InputProperties {
		require.Equal(t, name == "seed", in.Secret, "only seed is a secret input, not %s", name)
	}

	// Generated SDKs append Args to an object type's name for its input type, so a type named
	// WatchdogArgs would reach consumers as WatchdogArgsArgs.
	require.Equal(t, "#/types/envoy-infra:host:Watchdog", listener.InputProperties["watchdog"].Ref)
	require.Equal(t, "#/types/envoy-infra:host:Adopt", listener.InputProperties["adopt"].Ref)
	// The sender limit is two optional integers: unset is no limit.
	for _, input := range []string{"senderMessagesPerMinute", "senderMessageBurst"} {
		require.Equal(t, "integer", listener.InputProperties[input].Type, input)
		require.NotContains(t, listener.RequiredInputs, input)
	}
}

func TestSchemaServesTheNatsHubComponentWithASecretAuthKey(t *testing.T) {
	s := servedSchema(t)
	hub, ok := s.Resources["envoy-infra:gcp:NatsHub"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:NatsHub")
	require.True(t, hub.IsComponent)
	require.ElementsMatch(t, []string{
		"users", "tailnetAuthKey", "hostname", "tailnetDnsName", "tags", "zone", "machineType", "diskType",
		"diskSizeGb", "natsImage", "tailscaleImage", "network", "subnetwork", "listener", "sessionUser",
		"authCallout", "privateProjects",
	}, slices.Collect(maps.Keys(hub.InputProperties)))
	require.ElementsMatch(t, []string{"tailnetAuthKey", "hostname", "tags", "zone", "natsImage", "tailscaleImage"},
		hub.RequiredInputs)
	for name, in := range hub.InputProperties {
		require.Equal(t, name == "tailnetAuthKey", in.Secret, "only tailnetAuthKey is a secret input, not %s", name)
	}
	require.Equal(t, "#/types/envoy-infra:gcp:NatsUser", hub.InputProperties["users"].Items.Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:HubListener", hub.InputProperties["listener"].Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:SessionUser", hub.InputProperties["sessionUser"].Ref)
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", hub.InputProperties["authCallout"].Ref)
	require.Equal(t, "boolean", hub.InputProperties["privateProjects"].Type)
	// The listener's whole property set is pinned, not its required inputs alone, so a property
	// added to it cannot stay invisible here.
	require.ElementsMatch(t, []string{
		"image", "seedSecret", "nkey", "allowedHosts", "senderMessagesPerMinute", "senderMessageBurst",
		"agentSecretsUrl", "agentSecretsAudience", "publicUrl",
	}, slices.Collect(maps.Keys(s.Types["envoy-infra:gcp:HubListener"].Properties)))
	require.ElementsMatch(t, []string{"image", "seedSecret", "nkey"}, s.Types["envoy-infra:gcp:HubListener"].Required)
	require.ElementsMatch(t, []string{"name", "nkey"}, s.Types["envoy-infra:gcp:SessionUser"].Required)
	require.ElementsMatch(t, []string{"natsUrl", "instanceGroup"}, slices.Collect(maps.Keys(hub.Properties)))

	// Generated SDKs append Args to an object type's name for its input type, so the Go names
	// NATSUserArgs, PermissionsArgs and RulesArgs would reach consumers doubled.
	user := s.Types["envoy-infra:gcp:NatsUser"]
	require.Equal(t, "#/types/envoy-infra:gcp:Permissions", user.Properties["permissions"].Ref)
	// One Rules type and one key field name for every NATS user input, the AWS components' and the
	// hub's, so a consumer running both writes them alike.
	require.Contains(t, user.Properties, "nkey")
	require.NotContains(t, user.Properties, "publicKey")
	require.Contains(t, user.Properties, "dispatchMachineId")
	require.Contains(t, user.Properties, "listenerMachineId")
	require.Equal(t, "boolean", user.Properties["daemon"].Type)
	// githubWebhook goes with listenerMachineId alone, so the schema takes it as an optional flag.
	require.Equal(t, "boolean", user.Properties["githubWebhook"].Type)
	require.NotContains(t, user.Required, "githubWebhook")
	for _, direction := range []string{"publish", "subscribe"} {
		require.Equal(t, "#/types/envoy-infra:nats:Rules",
			s.Types["envoy-infra:gcp:Permissions"].Properties[direction].Ref)
	}
	// core refuses an empty allow, so the schema requires it, and a generated SDK says so.
	require.ElementsMatch(t, []string{"allow"}, s.Types["envoy-infra:nats:Rules"].Required)
}

func TestSchemaServesTheClusteredNatsHubComponent(t *testing.T) {
	s := servedSchema(t)
	hub, ok := s.Resources["envoy-infra:gcp:ClusteredNatsHub"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:ClusteredNatsHub")
	require.True(t, hub.IsComponent)
	require.ElementsMatch(t, []string{
		"kubeconfig", "namespace", "name", "serviceName", "natsImage", "reloaderImage", "exporterImage",
		"natsReplicas", "streamMaxBytes", "maxFileStoreGb", "diskSizeGb", "storageClassName", "natsCpu", "natsMemory",
		"priorityClassName", "clientNamespaces", "monitorNamespaces", "metricsNamespaces", "users", "sessionUser",
		"authCallout", "privateProjects", "routeAuthorization", "listener", "tailnet", "tailnetAuthKey", "tailnetIdentity",
	}, slices.Collect(maps.Keys(hub.InputProperties)))
	require.ElementsMatch(t, []string{
		"kubeconfig", "namespace", "name", "serviceName", "natsImage", "reloaderImage", "exporterImage", "clientNamespaces",
	}, hub.RequiredInputs)
	for name, in := range hub.InputProperties {
		require.Equal(t, name == "kubeconfig" || name == "tailnetAuthKey", in.Secret, "only kubeconfig and tailnetAuthKey are secret inputs, not %s", name)
	}
	for _, input := range []string{"natsReplicas", "streamMaxBytes", "maxFileStoreGb", "diskSizeGb"} {
		require.Equal(t, "integer", hub.InputProperties[input].Type, input)
	}
	require.Equal(t, "#/types/envoy-infra:gcp:NatsUser", hub.InputProperties["users"].Items.Ref)
	require.Equal(t, "#/types/envoy-infra:gcp:SessionUser", hub.InputProperties["sessionUser"].Ref)
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", hub.InputProperties["authCallout"].Ref)
	require.Equal(t, "boolean", hub.InputProperties["privateProjects"].Type)
	// Generated SDKs append Args to an object type's name for its input type, so the Go names
	// ClusteredHubTailnetArgs and ClusteredHubListenerArgs would reach consumers doubled.
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubTailnet", hub.InputProperties["tailnet"].Ref)
	// The hub's own listener is the type tailnet.listener takes, declared beside the entry.
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubListener", hub.InputProperties["listener"].Ref)
	tailnet := s.Types["envoy-infra:gcp:ClusteredHubTailnet"]
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubListener", tailnet.Properties["listener"].Ref)
	require.ElementsMatch(t, []string{"serviceName", "tailnetDnsName", "tags", "replicas", "tailscaleImage", "listener"},
		slices.Collect(maps.Keys(tailnet.Properties)))
	// listener is optional in the entry, since the hub's own listener may declare it instead; the
	// resolver requires one of the two with tailnet.
	require.ElementsMatch(t, []string{"serviceName", "tailnetDnsName", "tags", "tailscaleImage"}, tailnet.Required)
	require.Equal(t, "integer", tailnet.Properties["replicas"].Type)
	require.Equal(t, "#/types/envoy-infra:gcp:TailnetIdentity", hub.InputProperties["tailnetIdentity"].Ref)
	identity := s.Types["envoy-infra:gcp:TailnetIdentity"]
	identityFields := []string{"clientId", "audience", "googleServiceAccount"}
	require.ElementsMatch(t, identityFields, slices.Collect(maps.Keys(identity.Properties)))
	require.ElementsMatch(t, identityFields, identity.Required)
	for name, in := range identity.Properties {
		require.Equal(t, "string", in.Type, "tailnetIdentity.%s", name)
		require.False(t, in.Secret, "tailnetIdentity.%s is no secret", name)
	}
	listener := s.Types["envoy-infra:gcp:ClusteredHubListener"]
	require.ElementsMatch(t, []string{
		"image", "machineId", "nkey", "seedSecretName", "seedSecretKey", "natsAudience", "clientNamespaces", "allowedHosts",
		"oidcIssuer", "oidcAudience", "oidcAccounts", "senderMessagesPerMinute", "senderMessageBurst", "cpu", "memory",
		"consumerNames", "replaceUnderHold",
	}, slices.Collect(maps.Keys(listener.Properties)))
	// The listener connects as its seed's user (nkey, seedSecretName, seedSecretKey) or, with
	// natsAudience, by its projected ServiceAccount token, so the schema requires neither
	// identity's inputs: the hub requires the seed's three where natsAudience is unset.
	require.ElementsMatch(t, []string{"image"}, listener.Required)
	require.Equal(t, "string", listener.Properties["natsAudience"].Type)
	require.False(t, listener.Properties["natsAudience"].Secret, "natsAudience is an audience, no secret")
	// The consumer-name mode and the writer hold's update rule: a plain string and a plain boolean,
	// optional, which a consumer's stack values give.
	require.Equal(t, "string", listener.Properties["consumerNames"].Type)
	require.Equal(t, "boolean", listener.Properties["replaceUnderHold"].Type)
	// The route credential is a Secret's name and key, never a value, so no property of it is a
	// secret and the schema holds no password field.
	require.Equal(t, "#/types/envoy-infra:gcp:ClusteredHubRouteAuthorization", hub.InputProperties["routeAuthorization"].Ref)
	route := s.Types["envoy-infra:gcp:ClusteredHubRouteAuthorization"]
	require.ElementsMatch(t, []string{"secretName", "secretKey", "stage"}, slices.Collect(maps.Keys(route.Properties)))
	require.ElementsMatch(t, []string{"secretName", "secretKey", "stage"}, route.Required)
	for name, in := range route.Properties {
		require.False(t, in.Secret, "routeAuthorization.%s is no secret", name)
	}

	require.ElementsMatch(t, []string{"serviceUrl", "podSelector", "statefulSetName", "tailnetNatsUrl", "tailnetEnvoyUrl"},
		slices.Collect(maps.Keys(hub.Properties)))
	for name, out := range hub.Properties {
		require.False(t, out.Secret, "%s is no secret", name)
	}
	require.Equal(t, "object", hub.Properties["podSelector"].Type)
	require.Equal(t, "string", hub.Properties["tailnetNatsUrl"].Type)
	// The tailnet URLs are null without tailnet, yet listed required: pulumi-go-provider keys a
	// component's outputs by the whole pulumi tag, so an output takes no optional tag.
	require.ElementsMatch(t, []string{"serviceUrl", "podSelector", "statefulSetName", "tailnetNatsUrl", "tailnetEnvoyUrl"},
		hub.Required)
}

func TestSchemaServesTheDispatchComponentWithItsSecrets(t *testing.T) {
	s := servedSchema(t)
	dispatch, ok := s.Resources["envoy-infra:gcp:Dispatch"]
	require.True(t, ok, "the schema lists envoy-infra:gcp:Dispatch")
	require.True(t, dispatch.IsComponent)
	// The whole input set is pinned with each input's secret flag, as the hubs' are, so an input
	// cannot reach the schema without this test deciding whether it holds a secret: one that does
	// and lacks `provider:"secret"` is stored in plain text in state and preview output.
	require.ElementsMatch(t, []string{
		"agentSecretsAudience", "agentSecretsUrl", "allowedNamespaces", "apiV1End", "appClientId", "appCpu",
		"appEphemeralStorage", "appId", "appMemory", "appPdbMinAvailable", "appPrivateKeySecretKey",
		"appPrivateKeySecretName", "azureChatApiVersion", "azureChatDeployment", "azureChatEndpoint",
		"azureChatScope", "azureChatTokensPerMinute", "azureClientId", "azureEmbedDeployment",
		"azureEmbedEndpoint", "azureEmbedKeySecret", "azureEmbedTokensPerMinute", "azureFederationAudience",
		"azureTenantId", "callerOwnsNetworkAdmissionAndSeedIam", "chatEndpoint", "chatModel",
		"chatTokenSecret", "cloudSqlProxyImage", "clusterOnly", "consumerNames", "databaseAvailabilityType",
		"databaseTier", "databaseVersion", "databaseWaitsFor", "deletionProtection", "envoyImage",
		"existingCluster", "existingDatabaseInstance", "existingNamespace", "formerOrigins",
		"frontDoorPdbMinAvailable", "frontDoorReplicas", "frontDoorToolsImage", "hostname", "iapAudience",
		"legionStatusScope", "listenerPdbMinAvailable", "listenerReplicas", "loadBalancerSourceRanges",
		"mergeWindowImage", "mergeWindowRepos", "namespace", "natsAudience", "natsInCluster", "natsReplicas",
		"natsSeedGrantsByUid", "natsSeedSecret", "natsUrl", "networkEndpointGroupName", "oidcAudience",
		"oidcIssuer", "outsideOrigin", "parentStatusRule", "pprofPort", "preStopSeconds",
		"priorityClassName", "projectOwnerFallback", "proxyCpu", "proxyEphemeralStorage", "proxyMemory",
		"publicOrigin", "rbacSecurityGroup", "region", "regionalNetwork", "replaceUnderHold", "replicas",
		"senderMessageBurst", "senderMessagesPerMinute", "servedOrigins", "signInClientId",
		"signInClientSecret", "signInDomain", "signInOutside", "signInPasskey", "signInWorkspaceDomains",
		"signingKeyGenerations", "streamMaxBytes", "tags", "tailnetAuthKey", "tailnetDnsName",
		"tailnetIdentity", "tailscaleImage", "terminationGracePeriodSeconds", "trustedProxyRanges",
		"verdictAppId",
	}, slices.Collect(maps.Keys(dispatch.InputProperties)))
	// chatTokenSecret names a Secret Manager secret whose value is a bearer token, so it carries
	// provider:"secret"; the app's key and the Azure embedder's key are reached by a secret's name
	// and key, which are plain.
	secrets := []string{"chatTokenSecret", "signInClientSecret", "tailnetAuthKey"}
	for name, in := range dispatch.InputProperties {
		require.Equal(t, slices.Contains(secrets, name), in.Secret, "whether %s is a secret input", name)
	}
	require.NotContains(t, dispatch.RequiredInputs, "tailnetAuthKey")
	require.Contains(t, dispatch.InputProperties, "tailnetIdentity")
	identity := dispatch.InputProperties["tailnetIdentity"]
	require.Equal(t, "#/types/envoy-infra:gcp:TailnetIdentity", identity.Ref)
	require.False(t, identity.Secret)
	require.NotContains(t, dispatch.RequiredInputs, "tailnetIdentity")
	// The verdict App's id, DISPATCH_VERDICT_APP_ID, is an optional plain string, named as the
	// listener's own input (aws:WebhookListener's verdictAppId).
	require.Equal(t, "string", dispatch.InputProperties["verdictAppId"].Type)
	require.NotContains(t, dispatch.RequiredInputs, "verdictAppId")
	// natsAudience, the audience of the projected token each of Dispatch's pods presents to the
	// NATS auth service in natsSeedSecret's place, is an optional plain string and no secret: the
	// broker and the kubelet both read it, and it admits nothing by itself.
	require.Equal(t, "string", dispatch.InputProperties["natsAudience"].Type)
	require.True(t, dispatch.InputProperties["natsAudience"].Plain)
	require.False(t, dispatch.InputProperties["natsAudience"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "natsAudience")
	// The Azure embedder's inputs are references and identifiers, never the key: the key form
	// takes a Secret Manager path, the keyless form a tenant and a client id. The answerer's are
	// references and identifiers too, and the Azure chat form takes no key at all.
	for _, input := range []string{
		"azureEmbedEndpoint", "azureEmbedDeployment", "azureEmbedTokensPerMinute", "azureEmbedKeySecret",
		"azureTenantId", "azureClientId", "azureFederationAudience",
		"azureChatEndpoint", "azureChatDeployment", "azureChatApiVersion", "azureChatScope",
		"azureChatTokensPerMinute", "chatEndpoint", "chatModel", "chatTokenSecret",
	} {
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// The consumer-name mode and the writer hold's update rule, as gcp:ClusteredHubListener takes
	// them: optional plain values, neither a secret.
	require.Equal(t, "string", dispatch.InputProperties["consumerNames"].Type)
	require.Equal(t, "boolean", dispatch.InputProperties["replaceUnderHold"].Type)
	for _, input := range []string{"consumerNames", "replaceUnderHold"} {
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// The profiler's port is an optional plain integer.
	require.Equal(t, "integer", dispatch.InputProperties["pprofPort"].Type)
	require.NotContains(t, dispatch.RequiredInputs, "pprofPort")
	// The end of /api/v1 is an optional plain string, an RFC 3339 time a program knows when it
	// runs, and no secret: a consumer's SDK sends it as a value, and leaves it out to set no end.
	require.Equal(t, "string", dispatch.InputProperties["apiV1End"].Type)
	require.True(t, dispatch.InputProperties["apiV1End"].Plain)
	require.False(t, dispatch.InputProperties["apiV1End"].Secret)
	require.NotContains(t, dispatch.RequiredInputs, "apiV1End")
	// The app pod's container sizes, envoy-dispatch's and cloud-sql-proxy's, are six optional
	// plain strings, Kubernetes quantities.
	for _, input := range []string{"appCpu", "appMemory", "proxyCpu", "proxyMemory", "appEphemeralStorage", "proxyEphemeralStorage"} {
		require.Equal(t, "string", dispatch.InputProperties[input].Type, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// The pods' disruption protection, the front door's and the listener's replica counts, the
	// listener's sender limit, the database's availability, the image cert-publish runs on and the
	// app pod's drain are optional plain strings and integers. Every input that configures
	// Dispatch is optional in the schema: a generated Go SDK's constructor refuses a nil required
	// input, so a cluster-only consumer could not call the component at all while one stayed
	// required, and the resolver is what requires it with clusterOnly off.
	for input, typ := range map[string]string{
		"priorityClassName": "string", "appPdbMinAvailable": "integer",
		"frontDoorPdbMinAvailable": "integer", "listenerPdbMinAvailable": "integer",
		"frontDoorReplicas": "integer", "listenerReplicas": "integer",
		"senderMessagesPerMinute": "integer", "senderMessageBurst": "integer",
		"databaseAvailabilityType": "string", "frontDoorToolsImage": "string",
		"preStopSeconds": "integer", "terminationGracePeriodSeconds": "integer",
	} {
		require.Equal(t, typ, dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// The served and former addresses and the trusted proxy ranges are optional lists of strings,
	// none a secret: origins and CIDRs, rendered as plain settings.
	for _, input := range []string{"servedOrigins", "formerOrigins", "trustedProxyRanges"} {
		require.Equal(t, "array", dispatch.InputProperties[input].Type, input)
		require.Equal(t, "string", dispatch.InputProperties[input].Items.Type, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// clusterOnly, which builds the cluster alone, is an optional plain boolean: it decides which
	// resources register, so it is never another resource's output, and a stack that sets nothing
	// sends no property at all, leaving an applied stack's inputs where they are.
	require.Equal(t, "boolean", dispatch.InputProperties["clusterOnly"].Type)
	require.True(t, dispatch.InputProperties["clusterOnly"].Plain)
	// existingCluster, the GKE cluster the component runs Dispatch in rather than one of its own,
	// is an optional object, not secret: the component looks the cluster up before it registers
	// anything, so it is a plain Go field, which Construct refuses as another resource's output
	// (gcp's TestConstructRefusesAnExistingClusterFromAnotherResource). The schema cannot say so:
	// pulumi-go-provider v1.7.0 serves a struct reference with no plain flag (infer/schema.go,
	// structReferenceToken), as it serves every object input of this plugin. Generated SDKs append
	// Args to an object type's name for its input type, so the Go name DispatchClusterArgs would
	// reach consumers doubled; the type's name and location are both strings, and both required.
	existingCluster := dispatch.InputProperties["existingCluster"]
	require.Equal(t, "#/types/envoy-infra:gcp:DispatchCluster", existingCluster.Ref)
	require.NotContains(t, dispatch.RequiredInputs, "existingCluster")
	cluster := s.Types["envoy-infra:gcp:DispatchCluster"]
	require.ElementsMatch(t, []string{"name", "location"}, slices.Collect(maps.Keys(cluster.Properties)))
	for _, field := range []string{"name", "location"} {
		require.Equal(t, "string", cluster.Properties[field].Type, field)
	}
	require.ElementsMatch(t, []string{"name", "location"}, cluster.Required)
	// existingDatabaseInstance, the connection name of a Cloud SQL instance the component does not
	// make, is an optional string Input, neither plain nor secret: a consumer takes it from another
	// resource or stack (its replica's connectionName), and the component checks it for a seed
	// and for its shape once it resolves (gcp's
	// TestConstructTakesAnExistingDatabaseInstanceFromAnotherResource).
	existingDatabaseInstance := dispatch.InputProperties["existingDatabaseInstance"]
	require.Equal(t, "string", existingDatabaseInstance.Type)
	require.False(t, existingDatabaseInstance.Plain)
	require.NotContains(t, dispatch.RequiredInputs, "existingDatabaseInstance")
	// regionalNetwork, false to register no Subnetwork, Router or RouterNat beside existingCluster,
	// is an optional plain boolean, not secret: it decides which resources register, so it is never
	// another resource's output, and a stack that sets nothing sends no property, keeping the
	// regional network it always had.
	require.Equal(t, "boolean", dispatch.InputProperties["regionalNetwork"].Type)
	require.True(t, dispatch.InputProperties["regionalNetwork"].Plain)
	require.NotContains(t, dispatch.RequiredInputs, "regionalNetwork")
	// callerOwnsNetworkAdmissionAndSeedIam, which leaves out the Router, the RouterNat, the
	// Connection and the NATS seed's four grants, and natsSeedGrantsByUid, false to leave out its two
	// grants by uid, are optional plain booleans, not secret: each decides which resources register,
	// so neither is another resource's output, and a stack that sets neither sends no property,
	// keeping what it registered before they existed.
	for _, input := range []string{"callerOwnsNetworkAdmissionAndSeedIam", "natsSeedGrantsByUid"} {
		require.Equal(t, "boolean", dispatch.InputProperties[input].Type, input)
		require.True(t, dispatch.InputProperties[input].Plain, input)
		require.False(t, dispatch.InputProperties[input].Secret, input)
		require.NotContains(t, dispatch.RequiredInputs, input)
	}
	// region and hostname, which name every cloud resource, are the only inputs the schema
	// requires: every other input configures Dispatch itself, which clusterOnly does not build.
	require.ElementsMatch(t, []string{"region", "hostname"}, dispatch.RequiredInputs)
	require.True(t, dispatch.Properties["agentToken"].Secret)
	for _, output := range []string{"serviceAccountIssuer", "serviceAccountSubject", "serviceAccountUid", "listenerServiceAccountUid"} {
		require.Equal(t, "string", dispatch.Properties[output].Type, output)
		require.False(t, dispatch.Properties[output].Secret, output)
	}
}

func TestSchemaServesTheNatsServiceComponentWithNoSecretInput(t *testing.T) {
	s := servedSchema(t)
	nats, ok := s.Resources["envoy-infra:aws:NatsService"]
	require.True(t, ok, "the schema lists envoy-infra:aws:NatsService")
	require.True(t, nats.IsComponent)
	// A consumer owns its secrets; the component takes references to them. The whole input set is
	// pinned, as the other components' are, so an input cannot reach the schema without this test
	// deciding whether it holds a secret.
	require.ElementsMatch(t, []string{
		"adopt", "authorization", "baseTags", "cloudMapNamespaceId", "cloudMapNamespaceName",
		"cloudMapServiceLogicalName", "cloudMapServiceName", "clusterArn", "configHeader", "configPath", "cpu",
		"executionRoleArn", "family", "logGroupName", "logRetentionDays", "memory",
		"metricFilterLogicalNamePrefix", "metricNamespace", "natsImage", "platformVersion", "region",
		"securityGroupId", "serverArgs", "subnetIds", "tailnetClientSecretArn", "tailnetEphemeral",
		"tailnetHostname", "tailnetTags", "tailscaleImage", "taskRoleArn", "vpcId", "waitForSteadyState",
	}, slices.Collect(maps.Keys(nats.InputProperties)))
	for name, input := range nats.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	// Generated SDKs append Args to an object type's name for its input type.
	require.Equal(t, "#/types/envoy-infra:aws:Authorization", nats.InputProperties["authorization"].Ref)
	// A user's rules are the shared nats:Rules.
	for _, direction := range []string{"publish", "subscribe"} {
		require.Equal(t, "#/types/envoy-infra:nats:Rules", s.Types["envoy-infra:aws:User"].Properties[direction].Ref, "aws:User's %s", direction)
	}
	// The callout is the shared nats:AuthCallout, as the hubs' authCallout is.
	require.Equal(t, "#/types/envoy-infra:nats:AuthCallout", s.Types["envoy-infra:aws:Authorization"].Properties["callout"].Ref)
	require.Equal(t, "boolean", s.Types["envoy-infra:aws:Authorization"].Properties["privateProjects"].Type)
	// Every input is required but the authorization and what belongs to it, and the optional
	// settings.
	require.ElementsMatch(t, []string{
		"authorization", "configHeader", "configPath", "tailnetEphemeral", "waitForSteadyState", "adopt",
	}, optionalInputs(nats.InputProperties, nats.RequiredInputs))
}

func TestSchemaServesTheWebhookListenerComponentWithNoSecretInput(t *testing.T) {
	listener, ok := servedSchema(t).Resources["envoy-infra:aws:WebhookListener"]
	require.True(t, ok, "the schema lists envoy-infra:aws:WebhookListener")
	require.True(t, listener.IsComponent)
	// A consumer owns its secrets; the component takes references to them. The whole input set is
	// pinned, as the other components' are, so an input cannot reach the schema without this test
	// deciding whether it holds a secret.
	require.ElementsMatch(t, []string{
		"adopt", "alarmTopicArn", "apiTokenSecretArn", "apiTokenSecretVersionId", "baseTags",
		"cloudMapNamespaceId", "cloudMapNamespaceName", "cloudMapServiceLogicalName", "cloudMapServiceName",
		"clusterArn", "cpu", "executionRoleArn", "executionRoleName", "family", "githubWebhookSecretArn", "image",
		"listenHost", "logGroupName", "logRetentionDays", "machineId", "memory", "mentionTrigger",
		"metricNamespace", "natsReplicas", "natsServiceArn", "natsUrls", "region", "reviewerAppId",
		"securityGroupId", "seedSecretArn", "senderMessageBurst", "senderMessagesPerMinute",
		"slackSigningSecretArn", "subnetIds", "targetGroupArn", "taskRoleArn", "verdictAppId", "webhooks",
	}, slices.Collect(maps.Keys(listener.InputProperties)))
	for name, input := range listener.InputProperties {
		require.False(t, input.Secret, "%s is not a secret input", name)
	}
	// Every input is required but the seed, each webhook's inputs, the verdict App's id, adopt and
	// the sender limit.
	require.ElementsMatch(t, []string{
		"seedSecretArn", "githubWebhookSecretArn", "slackSigningSecretArn", "reviewerAppId", "verdictAppId", "mentionTrigger", "adopt",
		"senderMessagesPerMinute", "senderMessageBurst",
	}, optionalInputs(listener.InputProperties, listener.RequiredInputs))
}

// optionalInputs are the names in properties that required does not list.
func optionalInputs[V any](properties map[string]V, required []string) []string {
	var optional []string
	for name := range properties {
		if !slices.Contains(required, name) {
			optional = append(optional, name)
		}
	}
	return optional
}

// Every integer input of every component the plugin serves refuses a fraction through Construct,
// as a typed SDK or Pulumi YAML program sends one, naming the component and the input, before the
// component registers anything. Each input is sent alone: the refusal runs before the component
// decodes its inputs, so no other input need be valid. The inputs come from the served schema, so
// an integer input is covered the day it is added.
func TestConstructRefusesAFractionInEveryIntegerInput(t *testing.T) {
	var covered int
	for typ, component := range servedSchema(t).Resources {
		for input, spec := range component.InputProperties {
			if spec.Type != "integer" {
				continue
			}
			covered++
			t.Run(typ+"/"+input, func(t *testing.T) {
				m := &pulumitest.Mocks{}
				_, err := pulumitest.Construct(t, m, typ, "example", map[string]pproperty.Value{input: pproperty.New(2.5)}, false, nil)
				require.EqualError(t, err, typ+" example: "+input+" 2.5 must be a whole number")
				require.Empty(t, m.Types())
			})
			// The check's refusal quotes the component's name, so a name holding an nkey seed is
			// left to the component, which refuses it first without quoting it.
			t.Run(typ+"/"+input+"/a seed as the name", func(t *testing.T) {
				seed, _ := testnats.User(t)
				m := &pulumitest.Mocks{}
				_, err := pulumitest.Construct(t, m, typ, seed, map[string]pproperty.Value{input: pproperty.New(2.5)}, false, nil)
				require.ErrorContains(t, err, "nkey seed")
				require.NotContains(t, err.Error(), seed)
				require.Empty(t, m.Types())
			})
		}
	}
	// aws:NatsService logRetentionDays; aws:WebhookListener logRetentionDays, natsReplicas,
	// senderMessagesPerMinute and senderMessageBurst; gcp:Dispatch replicas, pprofPort,
	// azureEmbedTokensPerMinute, senderMessagesPerMinute and senderMessageBurst; gcp:NatsHub
	// diskSizeGb; gcp:ClusteredNatsHub natsReplicas, streamMaxBytes, maxFileStoreGb and diskSizeGb;
	// host:Listener port, senderMessagesPerMinute and senderMessageBurst.
	require.GreaterOrEqual(t, covered, 18)
}
