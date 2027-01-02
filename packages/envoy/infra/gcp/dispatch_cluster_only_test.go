package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func dispatchClusterOnlyArgs() *gcp.DispatchArgs {
	return &gcp.DispatchArgs{Region: "us-central1", Hostname: "example-dispatch", ClusterOnly: pulumi.BoolRef(true)}
}

func runDispatchClusterOnly(t *testing.T, args *gcp.DispatchArgs) (*pulumitest.Mocks, error) {
	t.Helper()
	return runDispatchWithProviders(t, "example-dispatch", args, newGCPProvider)
}

var dispatchClusterOnlyTypes = []string{
	"gcp:compute/network:Network",
	"gcp:compute/subnetwork:Subnetwork",
	"gcp:compute/router:Router",
	"gcp:compute/routerNat:RouterNat",
	"gcp:container/cluster:Cluster",
}

func dispatchClusterOnlyGolden(t *testing.T) string {
	t.Helper()
	keep := append([]string{dispatchType, gcpProviderType}, dispatchClusterOnlyTypes...)
	var lines []string
	for _, line := range strings.Split(readGolden(t, "dispatch-registrations.golden"), "\n") {
		if typ, _, ok := strings.Cut(line, " "); ok && slices.Contains(keep, typ) {
			lines = append(lines, line+"\n")
		}
	}
	require.Len(t, lines, len(keep), "the golden holds one line for the component, the provider and each cluster resource")
	return strings.Join(lines, "")
}

func dispatchGoldenWithout(t *testing.T, dropped ...dispatchResourceName) string {
	t.Helper()
	var kept strings.Builder
	count := 0
	for _, line := range strings.SplitAfter(readGolden(t, "dispatch-registrations.golden"), "\n") {
		if slices.ContainsFunc(dropped, func(r dispatchResourceName) bool { return strings.HasPrefix(line, r.typ+" "+r.name+" ") }) {
			count++
			continue
		}
		kept.WriteString(line)
	}
	require.Equal(t, len(dropped), count, "the golden holds one line for each of %v", dropped)
	return kept.String()
}

// If this test fails because it is brittle, delete it.
func TestDispatchClusterOnlyRegistersTheClusterAlone(t *testing.T) {
	t.Parallel()
	m, err := runDispatchClusterOnly(t, dispatchClusterOnlyArgs())
	require.NoError(t, err)
	require.Equal(t, dispatchClusterOnlyGolden(t), dispatchRegistrations(m))
}

func TestDispatchClusterOnlyPassesDeletionProtectionToTheCluster(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		set  *bool
		want bool
	}{
		{"unset", nil, true},
		{"false", pulumi.BoolRef(false), false},
		{"true", pulumi.BoolRef(true), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchClusterOnlyArgs()
			args.DeletionProtection = row.set
			m, err := runDispatchClusterOnly(t, args)
			require.NoError(t, err)
			cluster := m.One(t, "gcp:container/cluster:Cluster").Inputs.Mappable()
			require.Equal(t, row.want, cluster["deletionProtection"])
		})
	}
}

func TestDispatchClusterOnlyTakesRegionalNetworkTrueAndRefusesFalse(t *testing.T) {
	t.Parallel()
	const refusal = "regionalNetwork false leaves the cluster clusterOnly builds no subnetwork: unset regionalNetwork"
	args := dispatchClusterOnlyArgs()
	args.RegionalNetwork = pulumi.BoolRef(false)
	_, err := gcp.ResolveDispatch(args)
	require.EqualError(t, err, refusal)
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "regionalNetwork", refused.Input)
	m, err := runDispatchClusterOnly(t, args)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+refusal)
	require.Equal(t, []string{gcpProviderType}, m.Types(), "the program's own gcp provider registered and nothing of the component's")

	args.RegionalNetwork = pulumi.BoolRef(true)
	_, err = gcp.ResolveDispatch(args)
	require.NoError(t, err)
	m, err = runDispatchClusterOnly(t, args)
	require.NoError(t, err)
	require.Equal(t, dispatchClusterOnlyGolden(t), dispatchRegistrations(m))
}

type dispatchInput struct {
	input string
	set   func(*gcp.DispatchArgs)
}

func dispatchClusterOnlyRefusals() []dispatchInput {
	return slices.Concat(dispatchSandboxTailnetGroup, dispatchSandboxSignInGroup, dispatchCancelAppGroup, []dispatchInput{
		{"signInWorkspaceDomains", func(a *gcp.DispatchArgs) { a.SignInWorkspaceDomains = []string{"example.net"} }},
		{"migrateStep", func(a *gcp.DispatchArgs) { a.MigrateStep = true }},
		{"migrateDeadlineSeconds", func(a *gcp.DispatchArgs) { a.MigrateDeadlineSeconds = pulumi.IntRef(300) }},
		{"parentStatusRuleProjects", func(a *gcp.DispatchArgs) { a.ParentStatusRuleProjects = []string{"ACME"} }},
		{"issueCreateScope", func(a *gcp.DispatchArgs) { a.IssueCreateScope = true }},
		{"issueCreateOutageProjects", func(a *gcp.DispatchArgs) { a.IssueCreateOutageProjects = []string{"LEGION"} }},
		{"meaningGraphBuildMemory", func(a *gcp.DispatchArgs) { a.MeaningGraphBuildMemory = pulumi.StringRef("52GB") }},
		{"meaningGraphBuildCpus", func(a *gcp.DispatchArgs) { a.MeaningGraphBuildCpus = pulumi.IntRef(4) }},
		{"meaningGraphBuildWorkers", func(a *gcp.DispatchArgs) { a.MeaningGraphBuildWorkers = pulumi.IntRef(0) }},
		{"meaningVectorArms", func(a *gcp.DispatchArgs) { a.MeaningVectorArms = pulumi.BoolRef(false) }},
		{"meaningSlots", func(a *gcp.DispatchArgs) { a.MeaningSlots = pulumi.IntRef(4) }},
		{"meaningPrewarmScope", func(a *gcp.DispatchArgs) { a.MeaningPrewarmScope = pulumi.StringRef("rerank") }},
		{"meaningPrewarmSessions", func(a *gcp.DispatchArgs) { a.MeaningPrewarmSessions = pulumi.IntRef(2) }},
		{"publicOrigin", func(a *gcp.DispatchArgs) { a.PublicOrigin = dispatchPublicOrigin }},
		{"servedOrigins", func(a *gcp.DispatchArgs) { a.ServedOrigins = []string{dispatchServedOrigin} }},
		{"formerOrigins", func(a *gcp.DispatchArgs) { a.FormerOrigins = []string{dispatchFormerOrigin} }},
		{"conversationFrameOrigins", func(a *gcp.DispatchArgs) { a.ConversationFrameOrigins = []string{"https://evals.example"} }},
		{"trustedProxyRanges", func(a *gcp.DispatchArgs) { a.TrustedProxyRanges = []string{"192.0.2.0/24"} }},
		{"iapAudience", func(a *gcp.DispatchArgs) { a.IapAudience = pulumi.String(dispatchIAPAudience) }},
		{"loadBalancerSourceRanges", func(a *gcp.DispatchArgs) { a.LoadBalancerSourceRanges = dispatchLoadBalancerRanges }},
		{"networkEndpointGroupName", func(a *gcp.DispatchArgs) { a.NetworkEndpointGroupName = dispatchNEGName }},
		{"envoyImage", func(a *gcp.DispatchArgs) { a.EnvoyImage = dispatchEnvoyImage }},
		{"cloudSqlProxyImage", func(a *gcp.DispatchArgs) { a.CloudSqlProxyImage = dispatchProxyImage }},
		{"mergeWindowImage", func(a *gcp.DispatchArgs) { a.MergeWindowImage = dispatchMergeWindowImage }},
		{"mergeWindowRepos", func(a *gcp.DispatchArgs) { a.MergeWindowRepos = []string{"owner-a/repo-a"} }},
		{"mergeWindowQueueCaps", func(a *gcp.DispatchArgs) { a.MergeWindowQueueCaps = map[string]int{"owner-a/repo-a": 6} }},
		{"mergeWindowRunningHolderLimits", func(a *gcp.DispatchArgs) {
			a.MergeWindowRunningHolderLimits = map[string]string{"owner-a/repo-a": "90m"}
		}},
		{"mergeBotModes", func(a *gcp.DispatchArgs) { a.MergeBotModes = map[string]string{"owner-a/repo-a": "print"} }},
		{"mergeBotGroupSizes", func(a *gcp.DispatchArgs) { a.MergeBotGroupSizes = map[string]int{"owner-a/repo-a": 4} }},
		{"mergeBotStacks", func(a *gcp.DispatchArgs) { a.MergeBotStacks = []string{"owner-a/repo-a"} }},
		{"mergeBotProfiles", func(a *gcp.DispatchArgs) { a.MergeBotProfiles = map[string]string{"owner-a/repo-a": "OWNER_A_BOT"} }},
		{"mergeWindowCIGateRepos", func(a *gcp.DispatchArgs) { a.MergeWindowCIGateRepos = []string{"owner-a/repo-a"} }},
		{"mergeBotRunnerGoogleServiceAccount", func(a *gcp.DispatchArgs) {
			a.MergeBotRunnerGoogleServiceAccount = "runner@example.iam.gserviceaccount.com"
		}},
		{"natsUrl", func(a *gcp.DispatchArgs) { a.NatsUrl = pulumi.String("nats://example-hub.example-tailnet.ts.net:4222") }},
		{"nativeNatsUrls", func(a *gcp.DispatchArgs) { a.NativeNatsUrls = []string{"nats://one.example:4222"} }},
		{"ownReplyInbox", func(a *gcp.DispatchArgs) { a.OwnReplyInbox = true }},
		{"roleDelivery", func(a *gcp.DispatchArgs) { a.RoleDelivery = "listener" }},
		{"sessionDelivery", func(a *gcp.DispatchArgs) { a.SessionDelivery = "listener" }},
		{"dispatchEndpoints", func(a *gcp.DispatchArgs) { a.DispatchEndpoints = true }},
		{"listenerRoleFront", func(a *gcp.DispatchArgs) { a.ListenerRoleFront = "off" }},
		{"listenerRoleGroup", func(a *gcp.DispatchArgs) { a.ListenerRoleGroup = "access-listener-{role}@example.com" }},
		{"listenerRolePrincipalPrefix", func(a *gcp.DispatchArgs) { a.ListenerRolePrincipalPrefix = "wp-" }},
		{"listenerIdTokenAccount", func(a *gcp.DispatchArgs) { a.ListenerIdTokenAccount = exampleListenerIDTokenAccount }},
		{"listenerIdTokenAudience", func(a *gcp.DispatchArgs) { a.ListenerIdTokenAudience = exampleListenerIDTokenAudience }},
		{"roleFrontNamespace", func(a *gcp.DispatchArgs) { a.RoleFrontNamespace = "envoy-front" }},
		{"roleFrontPods", func(a *gcp.DispatchArgs) { a.RoleFrontPods = map[string]string{"app": "envoy-listener-front"} }},
		{"natsSeedSecret", func(a *gcp.DispatchArgs) {
			a.NatsSeedSecret = pulumi.String("projects/example-project/secrets/example-nats-seed")
		}},
		{"natsAudience", func(a *gcp.DispatchArgs) { a.NatsAudience = dispatchNatsAudience }},
		{"agentSecretsUrl", func(a *gcp.DispatchArgs) { a.AgentSecretsUrl = "https://example-broker.internal.example" }},
		{"agentSecretsAudience", func(a *gcp.DispatchArgs) { a.AgentSecretsAudience = "example-broker-audience" }},
		{"githubReadBrokerProfile", func(a *gcp.DispatchArgs) { a.GitHubReadBrokerProfile = "EXAMPLE_GITHUB_READ" }},
		{"githubReadRepository", func(a *gcp.DispatchArgs) { a.GitHubReadRepository = "example/widgets" }},
		{"githubReadBrokerService", func(a *gcp.DispatchArgs) { a.GitHubReadBrokerService = "example-dispatch-reader" }},
		{"mergeWindowContentsBrokerProfile", func(a *gcp.DispatchArgs) {
			a.MergeWindowContentsBrokerProfile = "EXAMPLE_GITHUB_FETCH"
		}},
		{"brokerUrl", func(a *gcp.DispatchArgs) { a.BrokerUrl = "https://example-broker.internal.example" }},
		{"brokerProxyUrl", func(a *gcp.DispatchArgs) { a.BrokerProxyUrl = "http://example-broker.internal.example:3128" }},
		{"brokerCaConfigMap", func(a *gcp.DispatchArgs) { a.BrokerCaConfigMap = "example-airlock-ca-cert" }},
		{"brokerServiceAccount", func(a *gcp.DispatchArgs) { a.BrokerServiceAccount = pulumi.StringRef(dispatchBrokerAccount) }},
		{"oidcAudience", func(a *gcp.DispatchArgs) { a.OidcAudience = dispatchOidcAudience }},
		{"oidcIssuer", func(a *gcp.DispatchArgs) { a.OidcIssuer = dispatchOidcIssuer }},
		{"sessionMoveConsumers", func(a *gcp.DispatchArgs) {
			a.SessionMoveConsumers = []string{"system:serviceaccount:watch:agent-session-watch=other"}
		}},
		{"projectOwnerFallback", func(a *gcp.DispatchArgs) { a.ProjectOwnerFallback = "owner@example.com" }},
		{"appClientId", func(a *gcp.DispatchArgs) { a.AppClientId = "example-app-client-id" }},
		{"appId", func(a *gcp.DispatchArgs) { a.AppId = "123456" }},
		{"appPrivateKeySecretName", func(a *gcp.DispatchArgs) { a.AppPrivateKeySecretName = "example-app-key" }},
		{"appPrivateKeySecretKey", func(a *gcp.DispatchArgs) { a.AppPrivateKeySecretKey = "private-key.b64" }},
		{"githubLinkClientSecretName", func(a *gcp.DispatchArgs) { a.GitHubLinkClientSecretName = "example-github-link-oauth" }},
		{"githubLinkClientSecretKey", func(a *gcp.DispatchArgs) { a.GitHubLinkClientSecretKey = "link-key-not-a-secret" }},
		{"verdictAppId", func(a *gcp.DispatchArgs) { a.VerdictAppId = pulumi.StringRef("5341240") }},
		{"mergeGroupCancels", func(a *gcp.DispatchArgs) { a.MergeGroupCancels = []string{"acme/widgets/ci.yaml"} }},
		{"databaseVersion", func(a *gcp.DispatchArgs) { a.DatabaseVersion = pulumi.StringRef("POSTGRES_18") }},
		{"databaseTier", func(a *gcp.DispatchArgs) { a.DatabaseTier = pulumi.StringRef("db-custom-4-15360") }},
		{"databaseAvailabilityType", func(a *gcp.DispatchArgs) { a.DatabaseAvailabilityType = pulumi.StringRef("REGIONAL") }},
		{"databaseWaitsFor", func(a *gcp.DispatchArgs) { a.DatabaseWaitsFor = pulumi.String("example-ordering-value") }},
		{"databaseName", func(a *gcp.DispatchArgs) { a.DatabaseName = pulumi.StringRef(exampleDatabaseName) }},
		{"databaseUser", func(a *gcp.DispatchArgs) { a.DatabaseUser = pulumi.StringRef(exampleDatabaseUser) }},
		{"databasePassword", func(a *gcp.DispatchArgs) { a.DatabasePassword = pulumi.String(exampleDatabasePassword) }},
		{"namespace", func(a *gcp.DispatchArgs) { a.Namespace = pulumi.StringRef("example-namespace") }},
		{"existingNamespace", func(a *gcp.DispatchArgs) { a.ExistingNamespace = pulumi.BoolRef(true) }},
		{"existingCluster", func(a *gcp.DispatchArgs) { a.ExistingCluster = exampleExistingCluster() }},
		{"existingDatabaseInstance", func(a *gcp.DispatchArgs) { a.ExistingDatabaseInstance = pulumi.String(replicaConnectionName) }},
		{"existingNetwork", func(a *gcp.DispatchArgs) { a.ExistingNetwork = pulumi.StringRef(exampleExistingNetwork) }},
		{"adoptedNetwork", func(a *gcp.DispatchArgs) { a.AdoptedNetwork = &gcp.DispatchAdoptedNetworkArgs{} }},
		{"replicas", func(a *gcp.DispatchArgs) { a.Replicas = pulumi.IntRef(2) }},
		{"roles", func(a *gcp.DispatchArgs) {
			a.Roles = []gcp.DispatchRoleArgs{{Name: a.Hostname, Roles: []string{"all"}, Replicas: pulumi.IntRef(2)}}
		}},
		{"frontDoorReplicas", func(a *gcp.DispatchArgs) { a.FrontDoorReplicas = pulumi.IntRef(2) }},
		{"listenerReplicas", func(a *gcp.DispatchArgs) { a.ListenerReplicas = pulumi.IntRef(1) }},
		{"preStopSeconds", func(a *gcp.DispatchArgs) { a.PreStopSeconds = pulumi.IntRef(5) }},
		{"terminationGracePeriodSeconds", func(a *gcp.DispatchArgs) { a.TerminationGracePeriodSeconds = pulumi.IntRef(35) }},
		{"connectionBudget", func(a *gcp.DispatchArgs) {
			a.ConnectionBudget = &gcp.DispatchConnectionBudgetArgs{MaxConnections: 800, Roles: map[string]int{"server": 121}}
		}},
		{"natsInCluster", func(a *gcp.DispatchArgs) { a.NatsInCluster = pulumi.BoolRef(true) }},
		{"natsReplicas", func(a *gcp.DispatchArgs) { a.NatsReplicas = pulumi.IntRef(dispatchNatsReplicas) }},
		{"streamMaxBytes", func(a *gcp.DispatchArgs) { a.StreamMaxBytes = pulumi.IntRef(dispatchStreamMaxBytes) }},
		{"streamsOperatorMade", func(a *gcp.DispatchArgs) { a.StreamsOperatorMade = pulumi.BoolRef(true) }},
		{"senderMessagesPerMinute", func(a *gcp.DispatchArgs) { a.SenderMessagesPerMinute = pulumi.IntRef(60) }},
		{"senderMessageBurst", func(a *gcp.DispatchArgs) { a.SenderMessageBurst = pulumi.IntRef(10) }},
		{"signingKeyGenerations", func(a *gcp.DispatchArgs) { a.SigningKeyGenerations = []int{0, 1} }},
		{"signingKeys", func(a *gcp.DispatchArgs) {
			a.SigningKeys = []gcp.DispatchSigningKeyArgs{{Generation: pulumi.IntRef(0)}}
		}},
		{"sharedAgentToken", func(a *gcp.DispatchArgs) { a.SharedAgentToken = pulumi.BoolRef(false) }},
		{"pushKeySecretName", func(a *gcp.DispatchArgs) { a.PushKeySecretName = "example-push-key" }},
		{"pushKeySecretKey", func(a *gcp.DispatchArgs) { a.PushKeySecretKey = "value" }},
		{"keepGeneratedPushKey", func(a *gcp.DispatchArgs) { a.KeepGeneratedPushKey = true }},
		{"signInClientSecretName", func(a *gcp.DispatchArgs) { a.SignInClientSecretName = "example-sign-in" }},
		{"signInClientSecretKey", func(a *gcp.DispatchArgs) { a.SignInClientSecretKey = "value" }},
		{"listenerSharedToken", func(a *gcp.DispatchArgs) { a.ListenerSharedToken = pulumi.BoolRef(false) }},
		{"appCpu", func(a *gcp.DispatchArgs) { a.AppCpu = pulumi.StringRef("1") }},
		{"appMemory", func(a *gcp.DispatchArgs) { a.AppMemory = pulumi.StringRef("4Gi") }},
		{"proxyCpu", func(a *gcp.DispatchArgs) { a.ProxyCpu = pulumi.StringRef("1") }},
		{"proxyMemory", func(a *gcp.DispatchArgs) { a.ProxyMemory = pulumi.StringRef("2Gi") }},
		{"appEphemeralStorage", func(a *gcp.DispatchArgs) { a.AppEphemeralStorage = pulumi.StringRef("2Gi") }},
		{"proxyEphemeralStorage", func(a *gcp.DispatchArgs) { a.ProxyEphemeralStorage = pulumi.StringRef("1Gi") }},
		{"pprofPort", func(a *gcp.DispatchArgs) { a.PprofPort = pulumi.IntRef(6060) }},
		{"eventStore", setEventStore},
		{"priorityClassName", func(a *gcp.DispatchArgs) { a.PriorityClassName = pulumi.StringRef("example-priority") }},
		{"appPdbMinAvailable", func(a *gcp.DispatchArgs) { a.AppPdbMinAvailable = pulumi.IntRef(1) }},
		{"frontDoorPdbMinAvailable", func(a *gcp.DispatchArgs) { a.FrontDoorPdbMinAvailable = pulumi.IntRef(1) }},
		{"listenerPdbMinAvailable", func(a *gcp.DispatchArgs) { a.ListenerPdbMinAvailable = pulumi.IntRef(1) }},
		{"allowedNamespaces", func(a *gcp.DispatchArgs) { a.AllowedNamespaces = []string{"envoy"} }},
		{"azureEmbedEndpoint", func(a *gcp.DispatchArgs) { a.AzureEmbedEndpoint = pulumi.String(azureEmbedEndpoint) }},
		{"azureEmbedDeployment", func(a *gcp.DispatchArgs) { a.AzureEmbedDeployment = pulumi.String("example-embed-deployment") }},
		{"azureEmbedHedgeDeployment", func(a *gcp.DispatchArgs) { a.AzureEmbedHedgeDeployment = pulumi.String("example-hedge-deployment") }},
		{"azureEmbedKeepWarmInterval", func(a *gcp.DispatchArgs) { a.AzureEmbedKeepWarmInterval = pulumi.StringRef("45s") }},
		{"azureEmbedKeepWarmDeployment", func(a *gcp.DispatchArgs) {
			a.AzureEmbedKeepWarmDeployment = pulumi.String("example-embed-deployment")
		}},
		{"azureEmbedTokensPerMinute", func(a *gcp.DispatchArgs) { a.AzureEmbedTokensPerMinute = pulumi.IntRef(300000) }},
		{"azureEmbedKeySecret", func(a *gcp.DispatchArgs) { a.AzureEmbedKeySecret = pulumi.String(azureEmbedKeySecret) }},
		{"azureRerankEndpoint", func(a *gcp.DispatchArgs) { a.AzureRerankEndpoint = pulumi.String("https://rerank.example") }},
		{"azureRerankDeployment", func(a *gcp.DispatchArgs) { a.AzureRerankDeployment = pulumi.String("example-pro") }},
		{"rerankTimeout", func(a *gcp.DispatchArgs) { a.RerankTimeout = pulumi.StringRef("650ms") }},
		{"rerankEverySearch", func(a *gcp.DispatchArgs) { a.RerankEverySearch = pulumi.BoolRef(false) }},
		{"azureTenantId", func(a *gcp.DispatchArgs) { a.AzureTenantId = pulumi.String(azureTenantID) }},
		{"azureClientId", func(a *gcp.DispatchArgs) { a.AzureClientId = pulumi.String(azureClientID) }},
		{"azureFederationAudience", func(a *gcp.DispatchArgs) {
			a.AzureFederationAudience = pulumi.StringRef("api://AzureADTokenExchange")
		}},
		{"azureChatEndpoint", func(a *gcp.DispatchArgs) {
			a.AzureChatEndpoint = pulumi.String("https://example.services.ai.azure.com/models")
		}},
		{"azureChatDeployment", func(a *gcp.DispatchArgs) { a.AzureChatDeployment = pulumi.String("example-chat") }},
		{"azureChatApiVersion", func(a *gcp.DispatchArgs) { a.AzureChatApiVersion = pulumi.StringRef("2024-05-01-preview") }},
		{"azureChatScope", func(a *gcp.DispatchArgs) {
			a.AzureChatScope = pulumi.StringRef("https://cognitiveservices.azure.com/.default")
		}},
		{"azureChatTokensPerMinute", func(a *gcp.DispatchArgs) { a.AzureChatTokensPerMinute = pulumi.IntRef(120000) }},
		{"chatEndpoint", func(a *gcp.DispatchArgs) { a.ChatEndpoint = pulumi.String("https://example.invalid/v1") }},
		{"chatModel", func(a *gcp.DispatchArgs) { a.ChatModel = pulumi.StringRef("example-chat-model") }},
		{"chatTokenSecret", func(a *gcp.DispatchArgs) {
			a.ChatTokenSecret = pulumi.String("projects/example-project/secrets/dispatch-chat")
		}},
		{"webSearchKind", func(a *gcp.DispatchArgs) { a.WebSearchKind = pulumi.StringRef("parallel") }},
		{"webSearchEndpoint", func(a *gcp.DispatchArgs) { a.WebSearchEndpoint = pulumi.String(webSearchEndpoint) }},
		{"webSearchKeySecret", func(a *gcp.DispatchArgs) { a.WebSearchKeySecret = pulumi.String(webSearchKeySecret) }},
		{"legionStateTokens", func(a *gcp.DispatchArgs) {
			a.LegionStateTokens = []gcp.DispatchLegionStateTokenArgs{legionStateToken("LEGION", "http://legion-legion.legion.svc:13370")}
		}},
		{"consumerNames", func(a *gcp.DispatchArgs) { a.ConsumerNames = "fresh" }},
		{"sourceCheck", func(a *gcp.DispatchArgs) { a.SourceCheck = true }},
		{"replaceUnderHold", func(a *gcp.DispatchArgs) { a.ReplaceUnderHold = true }},
		{"callerOwnsNetworkAdmissionAndSeedIam", func(a *gcp.DispatchArgs) { a.CallerOwnsNetworkAdmissionAndSeedIam = true }},
		{"natsSeedGrantsByUid", func(a *gcp.DispatchArgs) { a.NatsSeedGrantsByUid = pulumi.BoolRef(false) }},
	})
}

// If this test fails because it is brittle, delete it.
func TestDispatchClusterOnlyRefusesEveryDispatchInput(t *testing.T) {
	t.Parallel()
	for _, row := range dispatchClusterOnlyRefusals() {
		t.Run(row.input, func(t *testing.T) {
			args := dispatchClusterOnlyArgs()
			row.set(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.input+" configures Dispatch, which clusterOnly does not build: unset it, or unset clusterOnly")
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.input, refused.Input)
		})
	}
	_, err := gcp.ResolveDispatch(dispatchClusterOnlyArgs())
	require.NoError(t, err)
}

func TestMergeBotModesRefusedUnderClusterOnly(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stage", "land"} {
		t.Run(mode, func(t *testing.T) {
			args := dispatchClusterOnlyArgs()
			args.MergeBotModes = map[string]string{"owner-a/repo-a": mode}
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, "mergeBotModes configures Dispatch, which clusterOnly does not build: unset it, or unset clusterOnly")
		})
	}
}
