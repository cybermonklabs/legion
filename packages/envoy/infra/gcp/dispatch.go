package gcp

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"golang.org/x/net/idna"

	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/weborigin"
)

const dispatchType = "envoy-infra:gcp:Dispatch"

const (
	defaultDispatchDatabaseVersion = "POSTGRES_18"
	defaultDispatchDatabaseTier    = "db-custom-4-15360"
	defaultDispatchNamespace       = "dispatch"
	defaultDispatchDatabase        = "dispatch"
	defaultDispatchReplicas        = 1

	defaultDispatchFrontDoorReplicas = 2
	defaultDispatchListenerReplicas  = 1

	minDispatchReplicas = 1

	dispatchDefaultMaxSurge = 1

	dispatchStrategyRecreate      = "Recreate"
	dispatchStrategyRollingUpdate = "RollingUpdate"

	dispatchAvailabilityZonal    = "ZONAL"
	dispatchAvailabilityRegional = "REGIONAL"

	defaultAzureFederationAudience = "api://AzureADTokenExchange"

	dispatchAnswererAzure    = "azure"
	dispatchAnswererEndpoint = "endpoint"

	defaultDispatchAppCPU    = "1"
	defaultDispatchAppMemory = "4Gi"

	defaultDispatchProxyCPU    = "1"
	defaultDispatchProxyMemory = "2Gi"

	autopilotDefaultEphemeralStorage = "1Gi"

	defaultDispatchPreStopSeconds = 5
	defaultDispatchGraceSeconds   = defaultDispatchPreStopSeconds + dispatchStopGraceSeconds

	defaultDispatchMigrateDeadlineSeconds = 1800
	dispatchMigrateDeadlineFloorSeconds   = 120

	dispatchStopGraceSeconds = 30
)

var (
	autopilotPodMinCPU              = big.NewRat(1, 2)
	autopilotPodMaxCPU              = big.NewRat(30, 1)
	autopilotPodMinMemory           = new(big.Rat).SetInt64(512 << 20)
	autopilotPodMaxMemory           = new(big.Rat).SetInt64(110 << 30)
	autopilotMinGiBPerCPU           = big.NewRat(1, 1)
	autopilotMaxGiBPerCPU           = big.NewRat(13, 2)
	autopilotPodMinEphemeralStorage = new(big.Rat).SetInt64(10 << 20)
	autopilotPodMaxEphemeralStorage = new(big.Rat).SetInt64(10 << 30)
)

const computeAPIPrefix = "https://www.googleapis.com/compute/v1/"

var (
	tailnetDNSNameRule     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ts\.net$`)
	namespaceRule          = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	quantityRule           = regexp.MustCompile(`^([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+))(Ki|Mi|Gi|Ti|Pi|Ei|n|u|m|k|M|G|T|P|E|[eE][+-]?[0-9]+)?$`)
	clusterLocationRule    = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+(?:-[a-z])?$`)
	connectionNameRule     = regexp.MustCompile(`^(?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)+:)?[a-z][-a-z0-9]{4,28}[a-z0-9]:[a-z]+-[a-z]+[0-9]+:[a-z](?:[-a-z0-9]{0,96}[a-z0-9])?$`)
	postgresIdentifierRule = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	existingNetworkRule    = regexp.MustCompile(`^(?:(?:` + regexp.QuoteMeta(computeAPIPrefix) + `)?(projects/(?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)+:)?[a-z][-a-z0-9]{4,28}[a-z0-9]/global/networks/[a-z](?:[-a-z0-9]{0,61}[a-z0-9])?)|([a-z](?:[-a-z0-9]{0,61}[a-z0-9])?))$`)
)

var secretKeyChars = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

const secretKeyRule = `a Secret's key: letters, digits, "-", "_" and ".", at most 253 characters, and neither "." nor ".." nor ` +
	`one that begins with ".."`

func isSecretKey(key string) bool {
	return len(key) <= 253 && secretKeyChars.MatchString(key) && key != "." && key != ".." && !strings.HasPrefix(key, "..")
}

// DispatchArgs are the inputs of an envoy-infra:gcp:Dispatch. Every field of a plain Go type is a
// value the consumer's program knows when it runs; the pulumi.*Input fields may come from another
// resource or stack.
type DispatchArgs struct {
	Region          string               `pulumi:"region"`
	Hostname        string               `pulumi:"hostname"`
	TailnetDnsName  string               `pulumi:"tailnetDnsName,optional"`
	Tags            []string             `pulumi:"tags,optional"`
	TailnetAuthKey  pulumi.StringInput   `pulumi:"tailnetAuthKey,optional" provider:"secret"`
	TailnetIdentity *TailnetIdentityArgs `pulumi:"tailnetIdentity,optional"`

	EnvoyImage                         string            `pulumi:"envoyImage,optional"`
	TailscaleImage                     string            `pulumi:"tailscaleImage,optional"`
	CloudSqlProxyImage                 string            `pulumi:"cloudSqlProxyImage,optional"`
	MergeWindowImage                   string            `pulumi:"mergeWindowImage,optional"`
	MergeWindowRepos                   []string          `pulumi:"mergeWindowRepos,optional"`
	MergeWindowQueueCaps               map[string]int    `pulumi:"mergeWindowQueueCaps,optional"`
	MergeWindowRunningHolderLimits     map[string]string `pulumi:"mergeWindowRunningHolderLimits,optional"`
	MergeBotModes                      map[string]string `pulumi:"mergeBotModes,optional"`
	MergeBotGroupSizes                 map[string]int    `pulumi:"mergeBotGroupSizes,optional"`
	MergeBotStacks                     []string          `pulumi:"mergeBotStacks,optional"`
	MergeBotProfiles                   map[string]string `pulumi:"mergeBotProfiles,optional"`
	MergeWindowCIGateRepos             []string          `pulumi:"mergeWindowCIGateRepos,optional"`
	MergeBotRunnerGoogleServiceAccount string            `pulumi:"mergeBotRunnerGoogleServiceAccount,optional"`
	FrontDoorToolsImage                string            `pulumi:"frontDoorToolsImage,optional"`

	NatsUrl           pulumi.StringInput `pulumi:"natsUrl,optional"`
	NativeNatsUrls    []string           `pulumi:"nativeNatsUrls,optional"`
	NatsSeedSecret    pulumi.StringInput `pulumi:"natsSeedSecret,optional"`
	NatsAudience      string             `pulumi:"natsAudience,optional"`
	OwnReplyInbox     bool               `pulumi:"ownReplyInbox,optional"`
	RoleDelivery      string             `pulumi:"roleDelivery,optional"`
	SessionDelivery   string             `pulumi:"sessionDelivery,optional"`
	DispatchEndpoints bool               `pulumi:"dispatchEndpoints,optional"`

	ListenerRoleFront           string `pulumi:"listenerRoleFront,optional"`
	ListenerRoleGroup           string `pulumi:"listenerRoleGroup,optional"`
	ListenerRolePrincipalPrefix string `pulumi:"listenerRolePrincipalPrefix,optional"`
	ListenerIdTokenAccount      string `pulumi:"listenerIdTokenAccount,optional"`
	ListenerIdTokenAudience     string `pulumi:"listenerIdTokenAudience,optional"`

	RoleFrontNamespace string            `pulumi:"roleFrontNamespace,optional"`
	RoleFrontPods      map[string]string `pulumi:"roleFrontPods,optional"`

	SignInClientId            string             `pulumi:"signInClientId,optional"`
	SignInClientSecret        pulumi.StringInput `pulumi:"signInClientSecret,optional" provider:"secret"`
	SignInClientSecretName    string             `pulumi:"signInClientSecretName,optional"`
	SignInClientSecretKey     string             `pulumi:"signInClientSecretKey,optional"`
	SignInDomain              string             `pulumi:"signInDomain,optional"`
	SignInWorkspaceDomains    []string           `pulumi:"signInWorkspaceDomains,optional"`
	OutsideOrigin             *string            `pulumi:"outsideOrigin,optional"`
	SignInOutside             *bool              `pulumi:"signInOutside,optional"`
	SignInPasskey             *bool              `pulumi:"signInPasskey,optional"`
	MigrateStep               bool               `pulumi:"migrateStep,optional"`
	ParentStatusRuleProjects  []string           `pulumi:"parentStatusRuleProjects,optional"`
	IssueCreateScope          bool               `pulumi:"issueCreateScope,optional"`
	IssueCreateOutageProjects []string           `pulumi:"issueCreateOutageProjects,optional"`
	MeaningGraphBuildMemory   *string            `pulumi:"meaningGraphBuildMemory,optional"`
	MeaningGraphBuildCpus     *int               `pulumi:"meaningGraphBuildCpus,optional"`
	MeaningGraphBuildWorkers  *int               `pulumi:"meaningGraphBuildWorkers,optional"`
	MeaningVectorArms         *bool              `pulumi:"meaningVectorArms,optional"`
	MeaningSlots              *int               `pulumi:"meaningSlots,optional"`
	MeaningPrewarmScope       *string            `pulumi:"meaningPrewarmScope,optional"`
	MeaningPrewarmSessions    *int               `pulumi:"meaningPrewarmSessions,optional"`
	PublicOrigin              string             `pulumi:"publicOrigin,optional"`
	ServedOrigins             []string           `pulumi:"servedOrigins,optional"`
	FormerOrigins             []string           `pulumi:"formerOrigins,optional"`
	ConversationFrameOrigins  []string           `pulumi:"conversationFrameOrigins,optional"`
	TrustedProxyRanges        []string           `pulumi:"trustedProxyRanges,optional"`
	IapAudience               pulumi.StringInput `pulumi:"iapAudience,optional"`
	LoadBalancerSourceRanges  []string           `pulumi:"loadBalancerSourceRanges,optional"`
	NetworkEndpointGroupName  string             `pulumi:"networkEndpointGroupName,optional"`

	RequireOutsideTaskArchitectSession bool `pulumi:"requireOutsideTaskArchitectSession,optional"`
	ForwardMergeManualResults          bool `pulumi:"forwardMergeManualResults,optional"`

	AgentSecretsUrl      string `pulumi:"agentSecretsUrl,optional"`
	AgentSecretsAudience string `pulumi:"agentSecretsAudience,optional"`

	GitHubReadBrokerProfile          string `pulumi:"githubReadBrokerProfile,optional"`
	GitHubReadRepository             string `pulumi:"githubReadRepository,optional"`
	GitHubReadBrokerService          string `pulumi:"githubReadBrokerService,optional"`
	MergeWindowContentsBrokerProfile string `pulumi:"mergeWindowContentsBrokerProfile,optional"`

	BrokerUrl            string  `pulumi:"brokerUrl,optional"`
	BrokerProxyUrl       string  `pulumi:"brokerProxyUrl,optional"`
	BrokerCaConfigMap    string  `pulumi:"brokerCaConfigMap,optional"`
	BrokerServiceAccount *string `pulumi:"brokerServiceAccount,optional"`

	OidcAudience string `pulumi:"oidcAudience,optional"`
	OidcIssuer   string `pulumi:"oidcIssuer,optional"`

	SessionMoveConsumers []string `pulumi:"sessionMoveConsumers,optional"`

	ProjectOwnerFallback string `pulumi:"projectOwnerFallback,optional"`

	AppClientId                   string   `pulumi:"appClientId,optional"`
	AppId                         string   `pulumi:"appId,optional"`
	AppPrivateKeySecretName       string   `pulumi:"appPrivateKeySecretName,optional"`
	AppPrivateKeySecretKey        string   `pulumi:"appPrivateKeySecretKey,optional"`
	GitHubLinkClientSecretName    string   `pulumi:"githubLinkClientSecretName,optional"`
	GitHubLinkClientSecretKey     string   `pulumi:"githubLinkClientSecretKey,optional"`
	VerdictAppId                  *string  `pulumi:"verdictAppId,optional"`
	MergeGroupCancels             []string `pulumi:"mergeGroupCancels,optional"`
	CancelAppClientId             string   `pulumi:"cancelAppClientId,optional"`
	CancelAppId                   string   `pulumi:"cancelAppId,optional"`
	CancelAppPrivateKeySecretName string   `pulumi:"cancelAppPrivateKeySecretName,optional"`
	CancelAppPrivateKeySecretKey  string   `pulumi:"cancelAppPrivateKeySecretKey,optional"`

	DatabaseVersion                      *string              `pulumi:"databaseVersion,optional"`
	DatabaseTier                         *string              `pulumi:"databaseTier,optional"`
	DeletionProtection                   *bool                `pulumi:"deletionProtection,optional"`
	DatabaseAvailabilityType             *string              `pulumi:"databaseAvailabilityType,optional"`
	DatabaseWaitsFor                     pulumi.StringInput   `pulumi:"databaseWaitsFor,optional"`
	DatabaseName                         *string              `pulumi:"databaseName,optional"`
	DatabaseUser                         *string              `pulumi:"databaseUser,optional"`
	DatabasePassword                     pulumi.StringInput   `pulumi:"databasePassword,optional" provider:"secret"`
	Namespace                            *string              `pulumi:"namespace,optional"`
	ExistingNamespace                    *bool                `pulumi:"existingNamespace,optional"`
	ExistingCluster                      *DispatchClusterArgs `pulumi:"existingCluster,optional"`
	ExistingDatabaseInstance             pulumi.StringInput   `pulumi:"existingDatabaseInstance,optional"`
	ExistingNetwork                      *string              `pulumi:"existingNetwork,optional"`
	RegionalNetwork                      *bool                `pulumi:"regionalNetwork,optional"`
	RbacSecurityGroup                    *string              `pulumi:"rbacSecurityGroup,optional"`
	CallerOwnsNetworkAdmissionAndSeedIam bool                 `pulumi:"callerOwnsNetworkAdmissionAndSeedIam,optional"`
	NatsSeedGrantsByUid                  *bool                `pulumi:"natsSeedGrantsByUid,optional"`

	AdoptedNetwork *DispatchAdoptedNetworkArgs `pulumi:"adoptedNetwork,optional"`

	ClusterOnly *bool `pulumi:"clusterOnly,optional"`

	Replicas                      *int               `pulumi:"replicas,optional"`
	Roles                         []DispatchRoleArgs `pulumi:"roles,optional"`
	FrontDoorReplicas             *int               `pulumi:"frontDoorReplicas,optional"`
	ListenerReplicas              *int               `pulumi:"listenerReplicas,optional"`
	PreStopSeconds                *int               `pulumi:"preStopSeconds,optional"`
	TerminationGracePeriodSeconds *int               `pulumi:"terminationGracePeriodSeconds,optional"`
	MigrateDeadlineSeconds        *int               `pulumi:"migrateDeadlineSeconds,optional"`

	ListenerAlarms *ListenerAlarmsArgs `pulumi:"listenerAlarms,optional"`

	ConnectionBudget *DispatchConnectionBudgetArgs `pulumi:"connectionBudget,optional"`

	NatsInCluster           *bool  `pulumi:"natsInCluster,optional"`
	NatsReplicas            *int   `pulumi:"natsReplicas,optional"`
	StreamMaxBytes          *int   `pulumi:"streamMaxBytes,optional"`
	StreamsOperatorMade     *bool  `pulumi:"streamsOperatorMade,optional"`
	SenderMessagesPerMinute *int   `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int   `pulumi:"senderMessageBurst,optional"`
	ConsumerNames           string `pulumi:"consumerNames,optional"`
	SourceCheck             bool   `pulumi:"sourceCheck,optional"`
	ReplaceUnderHold        bool   `pulumi:"replaceUnderHold,optional"`

	SigningKeyGenerations []int                    `pulumi:"signingKeyGenerations,optional"`
	SigningKeys           []DispatchSigningKeyArgs `pulumi:"signingKeys,optional"`

	SharedAgentToken *bool `pulumi:"sharedAgentToken,optional"`

	PushKeySecretName    string `pulumi:"pushKeySecretName,optional"`
	PushKeySecretKey     string `pulumi:"pushKeySecretKey,optional"`
	KeepGeneratedPushKey bool   `pulumi:"keepGeneratedPushKey,optional"`

	ListenerSharedToken *bool `pulumi:"listenerSharedToken,optional"`

	AppCpu                *string `pulumi:"appCpu,optional"`
	AppMemory             *string `pulumi:"appMemory,optional"`
	ProxyCpu              *string `pulumi:"proxyCpu,optional"`
	ProxyMemory           *string `pulumi:"proxyMemory,optional"`
	AppEphemeralStorage   *string `pulumi:"appEphemeralStorage,optional"`
	ProxyEphemeralStorage *string `pulumi:"proxyEphemeralStorage,optional"`

	PprofPort *int `pulumi:"pprofPort,optional"`

	EventStore *DispatchEventStoreArgs `pulumi:"eventStore,optional"`

	PriorityClassName *string `pulumi:"priorityClassName,optional"`

	AppPdbMinAvailable       *int `pulumi:"appPdbMinAvailable,optional"`
	FrontDoorPdbMinAvailable *int `pulumi:"frontDoorPdbMinAvailable,optional"`
	ListenerPdbMinAvailable  *int `pulumi:"listenerPdbMinAvailable,optional"`

	AllowedNamespaces []string `pulumi:"allowedNamespaces,optional"`

	AzureEmbedEndpoint           pulumi.StringInput `pulumi:"azureEmbedEndpoint,optional"`
	AzureEmbedDeployment         pulumi.StringInput `pulumi:"azureEmbedDeployment,optional"`
	AzureEmbedHedgeDeployment    pulumi.StringInput `pulumi:"azureEmbedHedgeDeployment,optional"`
	AzureEmbedKeepWarmInterval   *string            `pulumi:"azureEmbedKeepWarmInterval,optional"`
	AzureEmbedKeepWarmDeployment pulumi.StringInput `pulumi:"azureEmbedKeepWarmDeployment,optional"`
	AzureEmbedTokensPerMinute    *int               `pulumi:"azureEmbedTokensPerMinute,optional"`

	AzureRerankEndpoint   pulumi.StringInput `pulumi:"azureRerankEndpoint,optional"`
	AzureRerankDeployment pulumi.StringInput `pulumi:"azureRerankDeployment,optional"`
	RerankTimeout         *string            `pulumi:"rerankTimeout,optional"`
	RerankEverySearch     *bool              `pulumi:"rerankEverySearch,optional"`

	AzureChatEndpoint        pulumi.StringInput `pulumi:"azureChatEndpoint,optional"`
	AzureChatDeployment      pulumi.StringInput `pulumi:"azureChatDeployment,optional"`
	AzureChatApiVersion      *string            `pulumi:"azureChatApiVersion,optional"`
	AzureChatScope           *string            `pulumi:"azureChatScope,optional"`
	AzureChatTokensPerMinute *int               `pulumi:"azureChatTokensPerMinute,optional"`

	ChatEndpoint    pulumi.StringInput `pulumi:"chatEndpoint,optional"`
	ChatModel       *string            `pulumi:"chatModel,optional"`
	ChatTokenSecret pulumi.StringInput `pulumi:"chatTokenSecret,optional" provider:"secret"`

	WebSearchKind      *string            `pulumi:"webSearchKind,optional"`
	WebSearchEndpoint  pulumi.StringInput `pulumi:"webSearchEndpoint,optional"`
	WebSearchKeySecret pulumi.StringInput `pulumi:"webSearchKeySecret,optional" provider:"secret"`

	LegionStateTokens []DispatchLegionStateTokenArgs `pulumi:"legionStateTokens,optional"`

	AzureEmbedKeySecret     pulumi.StringInput `pulumi:"azureEmbedKeySecret,optional"`
	AzureTenantId           pulumi.StringInput `pulumi:"azureTenantId,optional"`
	AzureClientId           pulumi.StringInput `pulumi:"azureClientId,optional"`
	AzureFederationAudience *string            `pulumi:"azureFederationAudience,optional"`
}

// Annotate supplies descriptions for the inline inputs; infer does not read field comments.
func (a *DispatchArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.GitHubReadBrokerProfile,
		"Broker profile that releases a GitHub App installation token directly for githubReadRepository. "+
			"Set with githubReadRepository, githubReadBrokerService, agentSecretsUrl and agentSecretsAudience. "+
			"Leave the primary GitHub App's appPrivateKeySecretName and appPrivateKeySecretKey unset. "+
			"Merge-group cancellation uses a separate App and still needs the primary App's key for event intake.")
	an.Describe(&a.GitHubReadRepository, "The one GitHub repository (owner/name) the broker reader may read.")
	an.Describe(&a.GitHubReadBrokerService, "Broker service already assigned to Dispatch's projected account for GitHub reads.")
	an.Describe(&a.MergeWindowContentsBrokerProfile, "Separate broker profile restricted to Contents read for the named repository. Required when the broker-backed GitHub reader runs a merge window. The conflict worker uses this profile to fetch commits.")
	an.Describe(&a.VerdictAppId, "ID of the App that writes legion-verdict. Use with the primary GitHub App or a broker-backed GitHub reader. Give a decimal ID from 1 through 9223372036854775807 with no leading zero.")
	an.Describe(&a.BrokerServiceAccount,
		"Google service account already served by the broker as dispatch-writer. "+
			"Set with brokerUrl, brokerProxyUrl and brokerCaConfigMap. "+
			"Sets DISPATCH_BROKER_SERVICE_ACCOUNT in the app container without granting permissions.")
	an.Describe(&a.SharedAgentToken,
		"Whether to give Dispatch a shared agent token. "+
			"When true (the default when unset), the component generates the RandomPassword "+
			"<hostname>-agent-token, puts it in the Secret <hostname>-dispatch as "+
			"DISPATCH_AGENT_TOKEN for the app's envoy-dispatch container to read, and exports it "+
			"as the agentToken output. "+
			"When false, it generates no such password, sets DISPATCH_AGENT_TOKEN in no Secret "+
			"and no container, and exports agentToken as the empty string, so Dispatch accepts "+
			"no shared agent token and every caller presents a credential of its own. "+
			"An envoyImage whose envoy-dispatch still requires DISPATCH_AGENT_TOKEN (one built "+
			"before the Dispatch release that makes the setting optional) refuses to start with "+
			"false. "+
			"clusterOnly refuses this input.")
	an.Describe(&a.SigningKeys,
		"The ordered key set of DISPATCH_SIGNING_KEY. "+
			"The first entry signs and seals, and every entry verifies and opens. "+
			"An entry is a generation, which the component generates, or the name and key of an existing Secret. "+
			"The list holds one generation at most. "+
			"Beside a list without a generation, signingKeyGenerations keeps replaced keys for one more update, and no new pod reads them.")
	an.Describe(&a.PushKeySecretName,
		"The existing Secret that holds the Web Push key, set together with pushKeySecretKey. "+
			"Set, the component generates no Web Push key unless keepGeneratedPushKey is true.")
	an.Describe(&a.KeepGeneratedPushKey,
		"Whether the component keeps the Web Push key that it generated beside the one that pushKeySecretName names. "+
			"Set it in the update that sets pushKeySecretName, and unset it in the next. "+
			"No new pod reads the kept key, and Pulumi no longer protects it.")
	an.Describe(&a.SignInClientSecretName,
		"The existing Secret that holds the sign-in client's secret, set together with signInClientSecretKey. "+
			"Beside it, signInClientSecret only stays in the component's Secret for one more update, and no new pod reads it there.")
	an.Describe(&a.ListenerSharedToken,
		"Whether the listener accepts a shared bearer token, which Dispatch also holds. True when unset. "+
			"When false, the component generates no such token, and the listener admits only the service-account token of Dispatch.")
	an.Describe(&a.SessionMoveConsumers,
		"Service accounts allowed to consume and assign session moves. "+
			"Use unique system:serviceaccount:<namespace>:<name>=<issuer name> entries. "+
			"Requires named oidcIssuer entries and oidcAudience. Unset or empty admits no session move consumers.")
	an.Describe(&a.AdoptedNetwork, "An externally owned VPC and subnet used by the cluster and Cloud SQL instance managed by this component.")
}

// DispatchClusterArgs name the GKE cluster existingCluster runs Dispatch in, as the gcp provider's
// getCluster takes it: the cluster's name and its location.
type DispatchClusterArgs struct {
	Name     string `pulumi:"name"`
	Location string `pulumi:"location"`
}

// Annotate names the type gcp:DispatchCluster in the schema, for the reason NATSUserArgs's
// gives.
func (c *DispatchClusterArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchCluster") }

// DispatchAdoptedNetworkArgs names the external network used by the resources Dispatch manages.
type DispatchAdoptedNetworkArgs struct {
	Network    string `pulumi:"network"`
	Subnetwork string `pulumi:"subnetwork"`
}

// Annotate describes the adopted network paths in the schema.
func (n *DispatchAdoptedNetworkArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchAdoptedNetwork")
	a.Describe(&n.Network, "The VPC network's project-qualified resource path or Compute self link.")
	a.Describe(&n.Subnetwork, "The subnet's project- and region-qualified resource path or Compute self link.")
}

// DispatchConnectionBudgetArgs are connectionBudget's terms: the instance's connections, each
// role's budget, the other processes that hold some of the instance's connections, and, under each
// role's key, the replicas that an apply lowering that workload's replicas lowers from.
type DispatchConnectionBudgetArgs struct {
	MaxConnections   int                   `pulumi:"maxConnections"`
	OtherDatabases   int                   `pulumi:"otherDatabases"`
	Roles            map[string]int        `pulumi:"roles"`
	OtherProcesses   []DispatchProcessArgs `pulumi:"otherProcesses,optional"`
	PreviousReplicas map[string]int        `pulumi:"previousReplicas,optional"`
}

// Annotate names the type gcp:DispatchConnectionBudget in the schema, for the reason
// NATSUserArgs's gives.
func (b *DispatchConnectionBudgetArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchConnectionBudget")
}

// DispatchProcessArgs are one kind of Dispatch process outside the roles that connectionBudget
// counts against the instance.
type DispatchProcessArgs struct {
	Kind        string `pulumi:"kind"`
	Count       int    `pulumi:"count"`
	Connections int    `pulumi:"connections"`
}

// Annotate names the type gcp:DispatchProcess in the schema, for the reason NATSUserArgs's gives.
func (p *DispatchProcessArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchProcess") }

// DispatchLegionStateTokenArgs is one project's Legion state reader token (legionStateTokens).
type DispatchLegionStateTokenArgs struct {
	Project  string             `pulumi:"project"`
	StateURL string             `pulumi:"stateUrl"`
	Secret   pulumi.StringInput `pulumi:"secret" provider:"secret"`
}

// Annotate names the type gcp:DispatchLegionStateToken in the schema, for the reason
// NATSUserArgs's gives.
func (t *DispatchLegionStateTokenArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchLegionStateToken")
}

func dispatchLegionStateTokens(tokens []DispatchLegionStateTokenArgs) (keys []string, urls string, err error) {
	keys = make([]string, 0, len(tokens))
	bindings := make([]string, 0, len(tokens))
	for i, token := range tokens {
		if !dispatchProjectKey.MatchString(token.Project) {
			return nil, "", core.InputErrorf("legionStateTokens", "legionStateTokens[%d].project %q is no Dispatch project key: %s", i, token.Project, contracts.ProjectKeyRule)
		}
		if slices.Contains(keys, token.Project) {
			return nil, "", core.InputErrorf("legionStateTokens", "legionStateTokens names project %s twice: Dispatch reads one token file for each project", token.Project)
		}
		stateURL, refusal := dispatchsettings.StateURL(token.StateURL)
		if refusal != "" {
			return nil, "", core.InputErrorf("legionStateTokens", "legionStateTokens[%d] (%s).stateUrl %s: it is the daemon URL that project's Legion setting names, the only URL Dispatch presents the token to", i, token.Project, refusal)
		}
		if token.Secret == nil {
			return nil, "", core.InputErrorf("legionStateTokens", "legionStateTokens[%d] (%s) names no secret: the Secret Manager secret whose value is that project's token", i, token.Project)
		}
		keys = append(keys, token.Project)
		bindings = append(bindings, token.Project+"="+stateURL)
	}
	return keys, strings.Join(bindings, ","), nil
}

var dispatchProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func dispatchOutageIssueProjects(projects []string) ([]string, error) {
	for i, project := range projects {
		if !dispatchProjectKey.MatchString(project) {
			return nil, core.InputErrorf("issueCreateOutageProjects", "issueCreateOutageProjects[%d] %q is no Dispatch project key: %s", i, project, contracts.ProjectKeyRule)
		}
		if slices.Contains(projects[:i], project) {
			return nil, core.InputErrorf("issueCreateOutageProjects", "issueCreateOutageProjects names %s twice", project)
		}
	}
	return slices.Clone(projects), nil
}

func dispatchSeededInput(args *DispatchArgs) (string, bool) {
	if input, ok := args.ListenerAlarms.seededInput("listenerAlarms"); ok {
		return input, true
	}
	for _, value := range []struct {
		input string
		value string
	}{
		{"region", args.Region},
		{"hostname", args.Hostname},
		{"tailnetDnsName", args.TailnetDnsName},
		{"envoyImage", args.EnvoyImage},
		{"tailscaleImage", args.TailscaleImage},
		{"cloudSqlProxyImage", args.CloudSqlProxyImage},
		{"frontDoorToolsImage", args.FrontDoorToolsImage},
		{"mergeWindowImage", args.MergeWindowImage},
		{"mergeBotRunnerGoogleServiceAccount", args.MergeBotRunnerGoogleServiceAccount},
		{"natsAudience", args.NatsAudience},
		{"roleDelivery", args.RoleDelivery},
		{"sessionDelivery", args.SessionDelivery},
		{"listenerRoleFront", args.ListenerRoleFront},
		{"listenerRoleGroup", args.ListenerRoleGroup},
		{"listenerRolePrincipalPrefix", args.ListenerRolePrincipalPrefix},
		{"listenerIdTokenAccount", args.ListenerIdTokenAccount},
		{"listenerIdTokenAudience", args.ListenerIdTokenAudience},
		{"roleFrontNamespace", args.RoleFrontNamespace},
		{"signInClientId", args.SignInClientId},
		{"signInClientSecretName", args.SignInClientSecretName},
		{"signInClientSecretKey", args.SignInClientSecretKey},
		{"signInDomain", args.SignInDomain},
		{"publicOrigin", args.PublicOrigin},
		{"networkEndpointGroupName", args.NetworkEndpointGroupName},
		{"agentSecretsUrl", args.AgentSecretsUrl},
		{"agentSecretsAudience", args.AgentSecretsAudience},
		{"githubReadBrokerProfile", args.GitHubReadBrokerProfile},
		{"githubReadRepository", args.GitHubReadRepository},
		{"githubReadBrokerService", args.GitHubReadBrokerService},
		{"mergeWindowContentsBrokerProfile", args.MergeWindowContentsBrokerProfile},
		{"brokerUrl", args.BrokerUrl},
		{"brokerProxyUrl", args.BrokerProxyUrl},
		{"brokerCaConfigMap", args.BrokerCaConfigMap},
		{"oidcAudience", args.OidcAudience},
		{"oidcIssuer", args.OidcIssuer},
		{"projectOwnerFallback", args.ProjectOwnerFallback},
		{"appClientId", args.AppClientId},
		{"appId", args.AppId},
		{"appPrivateKeySecretName", args.AppPrivateKeySecretName},
		{"appPrivateKeySecretKey", args.AppPrivateKeySecretKey},
		{"githubLinkClientSecretName", args.GitHubLinkClientSecretName},
		{"githubLinkClientSecretKey", args.GitHubLinkClientSecretKey},
		{"pushKeySecretName", args.PushKeySecretName},
		{"pushKeySecretKey", args.PushKeySecretKey},
		{"cancelAppClientId", args.CancelAppClientId},
		{"cancelAppId", args.CancelAppId},
		{"cancelAppPrivateKeySecretName", args.CancelAppPrivateKeySecretName},
		{"cancelAppPrivateKeySecretKey", args.CancelAppPrivateKeySecretKey},
		{"consumerNames", args.ConsumerNames},
	} {
		if bus.HoldsSeed(value.value) {
			return value.input, true
		}
	}
	for _, f := range tailnetIdentitySeedFields(args.TailnetIdentity) {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	for i, key := range args.SigningKeys {
		if bus.HoldsSeed(key.SecretName) || bus.HoldsSeed(key.SecretKey) {
			return fmt.Sprintf("signingKeys[%d]", i), true
		}
	}
	for i, tag := range args.Tags {
		if bus.HoldsSeed(tag) {
			return fmt.Sprintf("tags[%d]", i), true
		}
	}
	for i, repo := range args.MergeWindowRepos {
		if bus.HoldsSeed(repo) {
			return fmt.Sprintf("mergeWindowRepos[%d]", i), true
		}
	}
	for _, entry := range args.SessionMoveConsumers {
		if bus.HoldsSeed(entry) {
			return "sessionMoveConsumers", true
		}
	}
	for repo := range args.MergeWindowQueueCaps {
		if bus.HoldsSeed(repo) {
			return "mergeWindowQueueCaps", true
		}
	}
	for repo, limit := range args.MergeWindowRunningHolderLimits {
		if bus.HoldsSeed(repo) || bus.HoldsSeed(limit) {
			return "mergeWindowRunningHolderLimits", true
		}
	}
	for repo, mode := range args.MergeBotModes {
		if bus.HoldsSeed(repo) || bus.HoldsSeed(mode) {
			return "mergeBotModes", true
		}
	}
	for repo := range args.MergeBotGroupSizes {
		if bus.HoldsSeed(repo) {
			return "mergeBotGroupSizes", true
		}
	}
	for i, repo := range args.MergeBotStacks {
		if bus.HoldsSeed(repo) {
			return fmt.Sprintf("mergeBotStacks[%d]", i), true
		}
	}
	for repo, prefix := range args.MergeBotProfiles {
		if bus.HoldsSeed(repo) || bus.HoldsSeed(prefix) {
			return "mergeBotProfiles", true
		}
	}
	for i, repo := range args.MergeWindowCIGateRepos {
		if bus.HoldsSeed(repo) {
			return fmt.Sprintf("mergeWindowCIGateRepos[%d]", i), true
		}
	}
	for i, entry := range args.MergeGroupCancels {
		if bus.HoldsSeed(entry) {
			return fmt.Sprintf("mergeGroupCancels[%d]", i), true
		}
	}
	for i, domain := range args.SignInWorkspaceDomains {
		if bus.HoldsSeed(domain) {
			return fmt.Sprintf("signInWorkspaceDomains[%d]", i), true
		}
	}
	for i, key := range args.ParentStatusRuleProjects {
		if bus.HoldsSeed(key) {
			return fmt.Sprintf("parentStatusRuleProjects[%d]", i), true
		}
	}
	if args.VerdictAppId != nil && bus.HoldsSeed(*args.VerdictAppId) {
		return "verdictAppId", true
	}
	if args.DatabaseVersion != nil && bus.HoldsSeed(*args.DatabaseVersion) {
		return "databaseVersion", true
	}
	if args.DatabaseTier != nil && bus.HoldsSeed(*args.DatabaseTier) {
		return "databaseTier", true
	}
	if args.DatabaseAvailabilityType != nil && bus.HoldsSeed(*args.DatabaseAvailabilityType) {
		return "databaseAvailabilityType", true
	}
	if args.RbacSecurityGroup != nil && bus.HoldsSeed(*args.RbacSecurityGroup) {
		return "rbacSecurityGroup", true
	}
	if args.AppCpu != nil && bus.HoldsSeed(*args.AppCpu) {
		return "appCpu", true
	}
	if args.AppMemory != nil && bus.HoldsSeed(*args.AppMemory) {
		return "appMemory", true
	}
	if args.ProxyCpu != nil && bus.HoldsSeed(*args.ProxyCpu) {
		return "proxyCpu", true
	}
	if args.ProxyMemory != nil && bus.HoldsSeed(*args.ProxyMemory) {
		return "proxyMemory", true
	}
	if args.AppEphemeralStorage != nil && bus.HoldsSeed(*args.AppEphemeralStorage) {
		return "appEphemeralStorage", true
	}
	if args.ProxyEphemeralStorage != nil && bus.HoldsSeed(*args.ProxyEphemeralStorage) {
		return "proxyEphemeralStorage", true
	}
	if args.PriorityClassName != nil && bus.HoldsSeed(*args.PriorityClassName) {
		return "priorityClassName", true
	}
	if args.BrokerServiceAccount != nil && bus.HoldsSeed(*args.BrokerServiceAccount) {
		return "brokerServiceAccount", true
	}
	if args.Namespace != nil && bus.HoldsSeed(*args.Namespace) {
		return "namespace", true
	}
	for i, namespace := range args.AllowedNamespaces {
		if bus.HoldsSeed(namespace) {
			return fmt.Sprintf("allowedNamespaces[%d]", i), true
		}
	}
	for key, value := range args.RoleFrontPods {
		if bus.HoldsSeed(key) || bus.HoldsSeed(value) {
			return "roleFrontPods", true
		}
	}
	for i, cidr := range args.LoadBalancerSourceRanges {
		if bus.HoldsSeed(cidr) {
			return fmt.Sprintf("loadBalancerSourceRanges[%d]", i), true
		}
	}
	for i, origin := range args.ServedOrigins {
		if bus.HoldsSeed(origin) {
			return fmt.Sprintf("servedOrigins[%d]", i), true
		}
	}
	for i, origin := range args.FormerOrigins {
		if bus.HoldsSeed(origin) {
			return fmt.Sprintf("formerOrigins[%d]", i), true
		}
	}
	for i, origin := range args.ConversationFrameOrigins {
		if bus.HoldsSeed(origin) {
			return fmt.Sprintf("conversationFrameOrigins[%d]", i), true
		}
	}
	for i, cidr := range args.TrustedProxyRanges {
		if bus.HoldsSeed(cidr) {
			return fmt.Sprintf("trustedProxyRanges[%d]", i), true
		}
	}
	for i, project := range args.IssueCreateOutageProjects {
		if bus.HoldsSeed(project) {
			return fmt.Sprintf("issueCreateOutageProjects[%d]", i), true
		}
	}
	if args.MeaningGraphBuildMemory != nil && bus.HoldsSeed(*args.MeaningGraphBuildMemory) {
		return "meaningGraphBuildMemory", true
	}
	if args.MeaningPrewarmScope != nil && bus.HoldsSeed(*args.MeaningPrewarmScope) {
		return "meaningPrewarmScope", true
	}
	if args.AzureEmbedKeepWarmInterval != nil && bus.HoldsSeed(*args.AzureEmbedKeepWarmInterval) {
		return "azureEmbedKeepWarmInterval", true
	}
	if args.AzureFederationAudience != nil && bus.HoldsSeed(*args.AzureFederationAudience) {
		return "azureFederationAudience", true
	}
	if args.RerankTimeout != nil && bus.HoldsSeed(*args.RerankTimeout) {
		return "rerankTimeout", true
	}
	if args.AzureChatApiVersion != nil && bus.HoldsSeed(*args.AzureChatApiVersion) {
		return "azureChatApiVersion", true
	}
	if args.AzureChatScope != nil && bus.HoldsSeed(*args.AzureChatScope) {
		return "azureChatScope", true
	}
	if args.ChatModel != nil && bus.HoldsSeed(*args.ChatModel) {
		return "chatModel", true
	}
	if args.WebSearchKind != nil && bus.HoldsSeed(*args.WebSearchKind) {
		return "webSearchKind", true
	}
	if args.ExistingCluster != nil {
		if bus.HoldsSeed(args.ExistingCluster.Name) {
			return "existingCluster.name", true
		}
		if bus.HoldsSeed(args.ExistingCluster.Location) {
			return "existingCluster.location", true
		}
	}
	for i, entry := range args.Roles {
		if bus.HoldsSeed(entry.Name) {
			return fmt.Sprintf("roles[%d].name", i), true
		}
		for j, word := range entry.Roles {
			if bus.HoldsSeed(word) {
				return fmt.Sprintf("roles[%d].roles[%d]", i, j), true
			}
		}
		if entry.Cpu != nil && bus.HoldsSeed(*entry.Cpu) {
			return fmt.Sprintf("roles[%d].cpu", i), true
		}
		if entry.Memory != nil && bus.HoldsSeed(*entry.Memory) {
			return fmt.Sprintf("roles[%d].memory", i), true
		}
	}
	if b := args.ConnectionBudget; b != nil {
		for role := range b.Roles {
			if bus.HoldsSeed(role) {
				return "connectionBudget.roles", true
			}
		}
		for key := range b.PreviousReplicas {
			if bus.HoldsSeed(key) {
				return "connectionBudget.previousReplicas", true
			}
		}
		for i, process := range b.OtherProcesses {
			if bus.HoldsSeed(process.Kind) {
				return fmt.Sprintf("connectionBudget.otherProcesses[%d].kind", i), true
			}
		}
	}
	for _, value := range []struct {
		input string
		value *string
	}{
		{"databaseName", args.DatabaseName},
		{"databaseUser", args.DatabaseUser},
		{"existingNetwork", args.ExistingNetwork},
	} {
		if value.value != nil && bus.HoldsSeed(*value.value) {
			return value.input, true
		}
	}
	if network := args.AdoptedNetwork; network != nil {
		if bus.HoldsSeed(network.Network) {
			return "adoptedNetwork.network", true
		}
		if bus.HoldsSeed(network.Subnetwork) {
			return "adoptedNetwork.subnetwork", true
		}
	}
	return "", false
}

// Dispatch is Dispatch on GKE with Cloud SQL: on an Autopilot cluster of its own, or in the
// cluster existingCluster names, and on a Cloud SQL instance of its own, or on the one
// existingDatabaseInstance names, the two choices independent of each other. It is reached over a
// tailnet, at a public origin the deployment's own entrance serves, or inside its cluster alone.
type Dispatch struct {
	pulumi.ResourceState
	Url                       pulumi.StringOutput `pulumi:"url"`
	ClusterName               pulumi.StringOutput `pulumi:"clusterName"`
	DatabaseInstance          pulumi.StringOutput `pulumi:"databaseInstance"`
	Kubeconfig                pulumi.StringOutput `pulumi:"kubeconfig"`
	Principal                 pulumi.StringOutput `pulumi:"principal"`
	AgentToken                pulumi.StringOutput `pulumi:"agentToken" provider:"secret"`
	ServiceAccountIssuer      pulumi.StringOutput `pulumi:"serviceAccountIssuer"`
	ServiceAccountSubject     pulumi.StringOutput `pulumi:"serviceAccountSubject"`
	ServiceAccountUid         pulumi.StringOutput `pulumi:"serviceAccountUid"`
	ListenerServiceAccountUid pulumi.StringOutput `pulumi:"listenerServiceAccountUid"`
}

type dispatchSettings struct {
	clusterOnly                                 bool
	frontDoor, signInOn                         bool
	hostname, tailnetDNSName, region, namespace string
	publicOrigin                                string
	servedOrigins, formerOrigins                []string
	trustedProxyRanges                          []string
	conversationFrameOrigins                    []string
	iap                                         bool
	tags                                        []string
	images                                      struct{ envoy, tailscale, proxy, tools string }
	signIn                                      struct{ clientID, domain string }
	signInWorkspaceDomains                      []string
	migrateStep                                 bool
	migrateDeadlineSeconds                      int
	parentStatusRuleProjects                    []string
	issueCreateScope                            bool
	requireOutsideTaskArchitectSession          bool
	forwardMergeManualResults                   bool
	issueCreateOutageProjects                   []string
	meaningGraphBuildMemory                     *string
	meaningGraphBuildCPUs                       *int
	meaningGraphBuildWorkers                    *int
	meaningVectorArms                           *bool
	meaningSlots                                *int
	meaningPrewarmScope                         *string
	meaningPrewarmSessions                      *int
	legionStateTokens                           []string
	legionStateTokenURLs                        string
	databaseVersion, databaseTier               string
	databaseAvailabilityType                    string
	agentSecretsURL, agentSecretsAudience       string
	githubRead                                  dispatchGitHubRead
	broker                                      dispatchBroker
	nativeNATSURLs, natsAudience                string
	ownReplyInbox                               bool
	roleService                                 bool
	sessionsOverEnvoy, dispatchEndpoints        bool
	listenerRoleFront                           []string
	listenerIDToken                             dispatchListenerIDToken
	listenerFront                               *roleFrontPeer
	oidcAudience, oidcIssuer                    string
	sessionMoveConsumers                        string
	projectOwnerFallback                        string
	appClientID, appID, verdictAppID            string
	appKeySecretName, appKeySecretKey           string
	githubLinkClientSecretName                  string
	githubLinkClientSecretKey                   string
	mergeGroupCancel                            dispatchMergeGroupCancel
	deletionProtection, existingNamespace       bool
	replicas                                    int
	roles                                       []dispatchRole
	frontDoorReplicas, listenerReplicas         int
	natsInCluster                               bool
	natsReplicas, streamMaxBytes                int
	streamsOperatorMade                         bool
	senderMessagesPerMinute, senderMessageBurst int
	consumerNames                               string
	sourceCheck                                 bool
	replaceUnderHold                            bool
	signingKeyGenerations                       []int
	signingKeys                                 []dispatchSecretKey
	sharedAgentToken                            bool
	pushKey, signInClientSecret                 dispatchSecretKey
	generatedPushKey, listenerSharedToken       bool
	appResources                                dispatchAppResources
	pprofPort                                   int
	preStopSeconds, graceSeconds                int
	connectionBudgets                           map[string]dispatchConnectionBudget
	disruption                                  dispatchDisruption
	azure                                       dispatchAzure
	eventStore                                  bool
	answerer                                    dispatchAnswerer
	webSearch                                   dispatchWebSearch
	existingCluster                             *DispatchClusterArgs
	existingDatabaseInstance                    bool
	databaseName, databaseUser                  string
	existingNetwork                             string
	adoptedNetwork                              *DispatchAdoptedNetworkArgs
	regionalNetwork                             bool
	rbacSecurityGroup                           string
	callerOwnsNetworkAdmissionAndSeedIam        bool
	natsSeedGrantsByName, natsSeedGrantsByUID   bool
}

func (s dispatchSettings) socks5Proxy() string {
	if s.natsInCluster {
		return ""
	}
	return clusterLocal(s.hostname+"-tailnet", s.namespace) + ":" + strconv.Itoa(dispatchSOCKS5Port)
}

func (s dispatchSettings) clusterURL() string {
	return "http://" + clusterLocal(s.hostname, s.namespace) + ":8766"
}

func dispatchFrontDoorOrigin(hostname, tailnetDNSName string) string {
	return "https://" + core.TailnetHostName(hostname, tailnetDNSName)
}

func (s dispatchSettings) serverURL() string {
	switch {
	case s.publicOrigin != "":
		return s.publicOrigin
	case s.frontDoor:
		return dispatchFrontDoorOrigin(s.hostname, s.tailnetDNSName)
	}
	return s.clusterURL()
}

type dispatchAzure struct {
	embedder         bool
	key, keyless     bool
	tokensPerMinute  int
	audience         string
	keepWarmInterval string
	rerankTimeout    time.Duration
	rerankEvery      *bool
}

func newDispatchAzure(args *DispatchArgs) (dispatchAzure, error) {
	keyless := args.AzureTenantId != nil || args.AzureClientId != nil
	azure := dispatchAzure{embedder: args.AzureEmbedEndpoint != nil, keyless: keyless}
	if args.AzureRerankEndpoint == nil {
		if err := refuseDispatchInputsWithout("azureRerankEndpoint", "the endpoint enables Azure reranking", []dispatchInput{
			{"azureRerankDeployment", args.AzureRerankDeployment != nil},
			{"rerankTimeout", args.RerankTimeout != nil},
			{"rerankEverySearch", args.RerankEverySearch != nil},
		}); err != nil {
			return dispatchAzure{}, err
		}
	} else {
		if args.AzureRerankDeployment == nil {
			return dispatchAzure{}, core.InputErrorf("azureRerankDeployment", "azureRerankDeployment is required with azureRerankEndpoint")
		}
		if args.RerankTimeout == nil {
			return dispatchAzure{}, core.InputErrorf("rerankTimeout", "rerankTimeout is required with azureRerankEndpoint")
		}
		timeout, err := time.ParseDuration(strings.TrimSpace(*args.RerankTimeout))
		if err != nil || timeout <= 0 || timeout >= dispatchsettings.SearchStatementLimit {
			return dispatchAzure{}, core.InputErrorf("rerankTimeout", "rerankTimeout must be a positive Go duration below %s; Dispatch refuses a longer one at boot", dispatchsettings.SearchStatementLimit)
		}
		if !keyless {
			return dispatchAzure{}, core.InputErrorf("azureTenantId", "azureRerankEndpoint requires the shared federated sign-in: azureTenantId and azureClientId")
		}
		azure.rerankTimeout, azure.rerankEvery = timeout, args.RerankEverySearch
	}
	if args.AzureEmbedEndpoint == nil && args.AzureChatEndpoint == nil && args.AzureRerankEndpoint == nil {
		if err := refuseDispatchInputsWithout("azureEmbedEndpoint, azureChatEndpoint or azureRerankEndpoint", "the Azure sign-in is shared and needs an Azure service that reads it", []dispatchInput{
			{"azureTenantId", args.AzureTenantId != nil},
			{"azureClientId", args.AzureClientId != nil},
			{"azureFederationAudience", args.AzureFederationAudience != nil},
		}); err != nil {
			return dispatchAzure{}, err
		}
	}
	if args.AzureTenantId != nil && args.AzureClientId == nil {
		return dispatchAzure{}, core.InputErrorf("azureClientId", "azureClientId is required when azureTenantId is set: the keyless form takes both")
	}
	if args.AzureClientId != nil && args.AzureTenantId == nil {
		return dispatchAzure{}, core.InputErrorf("azureTenantId", "azureTenantId is required when azureClientId is set: the keyless form takes both")
	}
	if args.AzureFederationAudience != nil && !keyless {
		return dispatchAzure{}, core.InputErrorf("azureFederationAudience", "azureFederationAudience is set without azureTenantId and azureClientId: it is the keyless form's token audience")
	}
	if keyless {
		azure.audience = defaultAzureFederationAudience
		if args.AzureFederationAudience != nil {
			if *args.AzureFederationAudience == "" {
				return dispatchAzure{}, core.InputErrorf("azureFederationAudience", "azureFederationAudience is empty; leave it unset for %s", defaultAzureFederationAudience)
			}
			azure.audience = *args.AzureFederationAudience
		}
	}
	if !azure.embedder {
		if err := refuseDispatchInputsWithout("azureEmbedEndpoint", "every azureEmbed input configures the Azure embedder, which the endpoint turns on", []dispatchInput{
			{"azureEmbedDeployment", args.AzureEmbedDeployment != nil},
			{"azureEmbedHedgeDeployment", args.AzureEmbedHedgeDeployment != nil},
			{"azureEmbedKeepWarmInterval", args.AzureEmbedKeepWarmInterval != nil},
			{"azureEmbedKeepWarmDeployment", args.AzureEmbedKeepWarmDeployment != nil},
			{"azureEmbedTokensPerMinute", args.AzureEmbedTokensPerMinute != nil},
			{"azureEmbedKeySecret", args.AzureEmbedKeySecret != nil},
		}); err != nil {
			return dispatchAzure{}, err
		}
		return azure, nil
	}
	if args.AzureEmbedTokensPerMinute == nil {
		return dispatchAzure{}, core.InputErrorf("azureEmbedTokensPerMinute", "azureEmbedTokensPerMinute is required when azureEmbedEndpoint is set: the deployment's tokens-per-minute quota, which Dispatch paces its embedding by")
	}
	if *args.AzureEmbedTokensPerMinute <= 0 {
		return dispatchAzure{}, core.InputErrorf("azureEmbedTokensPerMinute", "azureEmbedTokensPerMinute %d must be a positive integer", *args.AzureEmbedTokensPerMinute)
	}
	if args.AzureEmbedKeySecret != nil && keyless {
		return dispatchAzure{}, core.InputErrorf("azureEmbedKeySecret", "azureEmbedKeySecret is set with azureTenantId or azureClientId: the key and keyless credential forms are exclusive, so set exactly one")
	}
	if args.AzureEmbedKeySecret == nil && !keyless {
		return dispatchAzure{}, core.InputErrorf("azureEmbedEndpoint", "azureEmbedEndpoint needs one credential: azureEmbedKeySecret, or azureTenantId with azureClientId")
	}
	azure.key = !keyless
	azure.tokensPerMinute = *args.AzureEmbedTokensPerMinute
	if args.AzureEmbedKeepWarmInterval != nil {
		interval, err := newDispatchKeepWarmInterval(*args.AzureEmbedKeepWarmInterval)
		if err != nil {
			return dispatchAzure{}, err
		}
		azure.keepWarmInterval = interval
	}
	return azure, nil
}

type dispatchAnswerer struct {
	place           string
	tokensPerMinute int
	apiVersion      string
	scope           string
	model           string
}

func newDispatchAnswerer(args *DispatchArgs, keyless bool) (dispatchAnswerer, error) {
	if args.AzureChatEndpoint == nil {
		if err := refuseDispatchInputsWithout("azureChatEndpoint", "every azureChat input configures the Azure answerer, which the endpoint turns on", []dispatchInput{
			{"azureChatDeployment", args.AzureChatDeployment != nil},
			{"azureChatApiVersion", args.AzureChatApiVersion != nil},
			{"azureChatScope", args.AzureChatScope != nil},
			{"azureChatTokensPerMinute", args.AzureChatTokensPerMinute != nil},
		}); err != nil {
			return dispatchAnswerer{}, err
		}
	}
	if args.ChatEndpoint == nil {
		if err := refuseDispatchInputsWithout("chatEndpoint", "every chat input configures the endpoint answerer, which the endpoint turns on", []dispatchInput{
			{"chatModel", args.ChatModel != nil},
			{"chatTokenSecret", args.ChatTokenSecret != nil},
		}); err != nil {
			return dispatchAnswerer{}, err
		}
	}
	if args.AzureChatEndpoint != nil && args.ChatEndpoint != nil {
		return dispatchAnswerer{}, core.InputErrorf("chatEndpoint", "chatEndpoint is set with azureChatEndpoint: one deployment names one answerer, so set exactly one")
	}
	switch {
	case args.AzureChatEndpoint != nil:
		return newDispatchAzureAnswerer(args, keyless)
	case args.ChatEndpoint != nil:
		return newDispatchEndpointAnswerer(args)
	}
	return dispatchAnswerer{}, nil
}

func newDispatchAzureAnswerer(args *DispatchArgs, keyless bool) (dispatchAnswerer, error) {
	answerer := dispatchAnswerer{place: dispatchAnswererAzure}
	if args.AzureChatTokensPerMinute == nil {
		return dispatchAnswerer{}, core.InputErrorf("azureChatTokensPerMinute", "azureChatTokensPerMinute is required when azureChatEndpoint is set: the deployment's tokens-per-minute quota, which Dispatch paces its answers by")
	}
	if *args.AzureChatTokensPerMinute <= 0 {
		return dispatchAnswerer{}, core.InputErrorf("azureChatTokensPerMinute", "azureChatTokensPerMinute %d must be a positive integer", *args.AzureChatTokensPerMinute)
	}
	answerer.tokensPerMinute = *args.AzureChatTokensPerMinute
	if args.AzureChatDeployment == nil {
		return dispatchAnswerer{}, core.InputErrorf("azureChatDeployment", "azureChatDeployment is required when azureChatEndpoint is set: the chat deployment's name, which each request sends as its model")
	}
	if !keyless {
		return dispatchAnswerer{}, core.InputErrorf("azureChatEndpoint", "azureChatEndpoint needs the keyless Azure sign-in: azureTenantId with azureClientId, since the Azure chat form takes no API key")
	}
	if args.AzureChatApiVersion != nil {
		if *args.AzureChatApiVersion == "" {
			return dispatchAnswerer{}, core.InputErrorf("azureChatApiVersion", "azureChatApiVersion is empty; leave it unset for a request that sends no api-version")
		}
		answerer.apiVersion = *args.AzureChatApiVersion
	}
	if args.AzureChatScope != nil {
		if *args.AzureChatScope == "" {
			return dispatchAnswerer{}, core.InputErrorf("azureChatScope", "azureChatScope is empty; leave it unset for the scope Dispatch asks for by default")
		}
		answerer.scope = *args.AzureChatScope
	}
	return answerer, nil
}

func newDispatchEndpointAnswerer(args *DispatchArgs) (dispatchAnswerer, error) {
	answerer := dispatchAnswerer{place: dispatchAnswererEndpoint}
	if args.ChatTokenSecret == nil {
		return dispatchAnswerer{}, core.InputErrorf("chatTokenSecret", "chatTokenSecret is required when chatEndpoint is set: the Secret Manager secret whose value is the bearer token every call presents")
	}
	if args.ChatModel == nil {
		return dispatchAnswerer{}, core.InputErrorf("chatModel", "chatModel is required when chatEndpoint is set: the model each request names")
	}
	if *args.ChatModel == "" {
		return dispatchAnswerer{}, core.InputErrorf("chatModel", "chatModel is empty; it is the model each request names")
	}
	answerer.model = *args.ChatModel
	return answerer, nil
}

const dispatchKeepWarmIntervalMin = time.Second

func newDispatchKeepWarmInterval(raw string) (string, error) {
	if raw == "" {
		return "", core.InputErrorf("azureEmbedKeepWarmInterval", "azureEmbedKeepWarmInterval is empty; leave it unset, or set it to 0, for no keep-warm")
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < 0 || (value > 0 && value < dispatchKeepWarmIntervalMin) {
		return "", core.InputErrorf("azureEmbedKeepWarmInterval", "azureEmbedKeepWarmInterval %q is not a Go duration of at least %s, such as 45s, or 0 for no keep-warm", raw, dispatchKeepWarmIntervalMin)
	}
	return raw, nil
}

const (
	dispatchGraphBuildWorkersMax      = 8
	dispatchGraphBuildMemoryMinKB     = 64 << 10
	dispatchGraphBuildMemoryCeilingKB = 44 << 20
	dispatchMaintenanceWorkMemMaxKB   = 2147483647
	dispatchMeaningSlotsMin           = 2
	dispatchMeaningSlotConnections    = 5
)

var (
	dispatchGraphBuildMemoryPattern = regexp.MustCompile(`^([0-9]+)(kB|MB|GB|TB)$`)
	dispatchGraphBuildMemoryUnitsKB = map[string]int64{"kB": 1, "MB": 1 << 10, "GB": 1 << 20, "TB": 1 << 30}
)

func refuseDispatchMeaning(args *DispatchArgs) error {
	workers := 0
	if args.MeaningGraphBuildWorkers != nil {
		workers = *args.MeaningGraphBuildWorkers
	}
	if workers < 0 || workers > dispatchGraphBuildWorkersMax {
		return core.InputErrorf("meaningGraphBuildWorkers", "meaningGraphBuildWorkers %d must be from 0 to %d", workers, dispatchGraphBuildWorkersMax)
	}
	cpus, unset := 1, " (its value when unset)"
	if args.MeaningGraphBuildCpus != nil {
		cpus, unset = *args.MeaningGraphBuildCpus, ""
	}
	if cpus < 1 {
		return core.InputErrorf("meaningGraphBuildCpus", "meaningGraphBuildCpus %d must be at least 1", cpus)
	}
	if cpus < 1+workers {
		return core.InputErrorf("meaningGraphBuildCpus", "meaningGraphBuildCpus %d%s is under 1 + meaningGraphBuildWorkers %d: each build counts one CPU and one for each worker", cpus, unset, workers)
	}
	if args.MeaningGraphBuildMemory != nil {
		if err := refuseDispatchGraphBuildMemory(strings.TrimSpace(*args.MeaningGraphBuildMemory), workers); err != nil {
			return err
		}
	}
	if args.MeaningPrewarmScope != nil {
		switch scope := strings.TrimSpace(*args.MeaningPrewarmScope); scope {
		case "", "graphs", "rerank":
		default:
			return core.InputErrorf("meaningPrewarmScope", "meaningPrewarmScope %q must be graphs or rerank", scope)
		}
	}
	if args.MeaningPrewarmSessions != nil && *args.MeaningPrewarmSessions < 1 {
		return core.InputErrorf("meaningPrewarmSessions", "meaningPrewarmSessions %d must be a positive integer", *args.MeaningPrewarmSessions)
	}
	if args.MeaningSlots != nil && *args.MeaningSlots < dispatchMeaningSlotsMin {
		return core.InputErrorf("meaningSlots", "meaningSlots %d must be at least %d: the related-item checks leave one slot to searches", *args.MeaningSlots, dispatchMeaningSlotsMin)
	}
	return nil
}

func refuseDispatchMeaningSlotConnections(s dispatchSettings) error {
	if s.meaningSlots == nil {
		return nil
	}
	shared := dispatchPoolTable[slices.IndexFunc(dispatchPoolTable[:], func(row dispatchPoolRow) bool { return row.name == "shared" })]
	size, mask := shared.defaultSize, roles.All
	for _, role := range s.roles {
		if !role.hasAPI() {
			continue
		}
		mask = role.roles
		if override := shared.override(role.poolSizes); override != nil {
			size = *override
		}
	}
	size -= shared.indexBuildsShare(mask)
	size -= min(dispatchRequestPoolConnections, size-dispatchSystemPoolFloor)
	if *s.meaningSlots > size/dispatchMeaningSlotConnections {
		return core.InputErrorf("meaningSlots", "meaningSlots %d is too many for the %d connections of the system pool, which pool %s (%s) leaves beside the request pool where api runs: the holder of a slot can have %d at once",
			*s.meaningSlots, size, shared.name, shared.setting, dispatchMeaningSlotConnections)
	}
	return nil
}

func refuseDispatchGraphBuildMemory(memory string, workers int) error {
	if memory == "" {
		return nil
	}
	parts := dispatchGraphBuildMemoryPattern.FindStringSubmatch(memory)
	if parts == nil {
		return core.InputErrorf("meaningGraphBuildMemory", "meaningGraphBuildMemory %q is no PostgreSQL size: write a whole number and kB, MB, GB or TB, such as 44GB", memory)
	}
	unitKB := dispatchGraphBuildMemoryUnitsKB[parts[2]]
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || number > dispatchMaintenanceWorkMemMaxKB/unitKB {
		return core.InputErrorf("meaningGraphBuildMemory", "meaningGraphBuildMemory %q is more than PostgreSQL's largest maintenance_work_mem, %dkB", memory, int64(dispatchMaintenanceWorkMemMaxKB))
	}
	if number*unitKB < dispatchGraphBuildMemoryMinKB {
		return core.InputErrorf("meaningGraphBuildMemory", "meaningGraphBuildMemory %q is under 64MB, the least a graph build gets", memory)
	}
	if workers > 0 && number*unitKB > dispatchGraphBuildMemoryCeilingKB {
		return core.InputErrorf("meaningGraphBuildMemory", "meaningGraphBuildMemory %q is more than 44GB with meaningGraphBuildWorkers %d: a parallel build takes nearly all of it as one shared-memory segment", memory, workers)
	}
	return nil
}

type dispatchRollingUpdate struct {
	maxUnavailable, maxSurge int
}

type dispatchStrategy struct {
	strategyType  string
	rollingUpdate *dispatchRollingUpdate
}

func dispatchStrategyFor(replicas, maxSurge int) dispatchStrategy {
	if replicas <= minDispatchReplicas {
		return dispatchStrategy{strategyType: dispatchStrategyRecreate}
	}
	return dispatchStrategy{
		strategyType:  dispatchStrategyRollingUpdate,
		rollingUpdate: &dispatchRollingUpdate{maxUnavailable: 0, maxSurge: maxSurge},
	}
}

type dispatchInput struct {
	input string
	set   bool
}

func dispatchTailnetInputs(args *DispatchArgs, clusterOnly bool) []dispatchInput {
	inputs := make([]dispatchInput, 0, 6)
	inputs = append(inputs,
		dispatchInput{"tailnetDnsName", args.TailnetDnsName != ""},
		dispatchInput{"tags", len(args.Tags) > 0},
	)
	if clusterOnly {
		inputs = append(inputs,
			dispatchInput{"tailnetAuthKey", args.TailnetAuthKey != nil},
			dispatchInput{"tailnetIdentity", args.TailnetIdentity != nil},
		)
	} else {
		inputs = append(inputs, dispatchInput{"tailnetAuthKey or tailnetIdentity", args.TailnetAuthKey != nil || args.TailnetIdentity != nil})
	}
	return append(inputs,
		dispatchInput{"tailscaleImage", args.TailscaleImage != ""},
		dispatchInput{"frontDoorToolsImage", args.FrontDoorToolsImage != ""},
	)
}

func dispatchSignInInputs(args *DispatchArgs) []dispatchInput {
	secret := "signInClientSecret"
	switch {
	case args.SignInClientSecret != nil:
	case args.SignInClientSecretName != "":
		secret = "signInClientSecretName"
	case args.SignInClientSecretKey != "":
		secret = "signInClientSecretKey"
	}
	return []dispatchInput{
		{"signInClientId", args.SignInClientId != ""},
		{secret, args.SignInClientSecret != nil || args.SignInClientSecretName != "" || args.SignInClientSecretKey != ""},
		{"signInDomain", args.SignInDomain != ""},
	}
}

func dispatchDatabaseInputs(args *DispatchArgs) []dispatchInput {
	return []dispatchInput{
		{"databaseVersion", args.DatabaseVersion != nil},
		{"databaseTier", args.DatabaseTier != nil},
		{"databaseAvailabilityType", args.DatabaseAvailabilityType != nil},
		{"databaseWaitsFor", args.DatabaseWaitsFor != nil},
	}
}

func dispatchClusterOnlyRefusals(args *DispatchArgs) []dispatchInput {
	return slices.Concat(dispatchTailnetInputs(args, true), dispatchSignInInputs(args), []dispatchInput{
		{"signInWorkspaceDomains", len(args.SignInWorkspaceDomains) > 0},
		{"migrateStep", args.MigrateStep},
		{"migrateDeadlineSeconds", args.MigrateDeadlineSeconds != nil},
		{"parentStatusRuleProjects", len(args.ParentStatusRuleProjects) > 0},
		{"issueCreateScope", args.IssueCreateScope},
		{"requireOutsideTaskArchitectSession", args.RequireOutsideTaskArchitectSession},
		{"forwardMergeManualResults", args.ForwardMergeManualResults},
		{"issueCreateOutageProjects", len(args.IssueCreateOutageProjects) > 0},
		{"meaningGraphBuildMemory", args.MeaningGraphBuildMemory != nil},
		{"meaningGraphBuildCpus", args.MeaningGraphBuildCpus != nil},
		{"meaningGraphBuildWorkers", args.MeaningGraphBuildWorkers != nil},
		{"meaningVectorArms", args.MeaningVectorArms != nil},
		{"meaningSlots", args.MeaningSlots != nil},
		{"meaningPrewarmScope", args.MeaningPrewarmScope != nil},
		{"meaningPrewarmSessions", args.MeaningPrewarmSessions != nil},
		{"legionStateTokens", len(args.LegionStateTokens) > 0},
		{"publicOrigin", args.PublicOrigin != ""},
		{"servedOrigins", len(args.ServedOrigins) > 0},
		{"formerOrigins", len(args.FormerOrigins) > 0},
		{"conversationFrameOrigins", len(args.ConversationFrameOrigins) > 0},
		{"trustedProxyRanges", len(args.TrustedProxyRanges) > 0},
		{"iapAudience", args.IapAudience != nil},
		{"loadBalancerSourceRanges", len(args.LoadBalancerSourceRanges) > 0},
		{"networkEndpointGroupName", args.NetworkEndpointGroupName != ""},
		{"envoyImage", args.EnvoyImage != ""},
		{"cloudSqlProxyImage", args.CloudSqlProxyImage != ""},
		{"mergeWindowImage", args.MergeWindowImage != ""},
		{"mergeWindowRepos", len(args.MergeWindowRepos) > 0},
		{"mergeWindowQueueCaps", len(args.MergeWindowQueueCaps) > 0},
		{"mergeWindowRunningHolderLimits", len(args.MergeWindowRunningHolderLimits) > 0},
		{"mergeBotModes", len(args.MergeBotModes) > 0},
		{"mergeBotGroupSizes", len(args.MergeBotGroupSizes) > 0},
		{"mergeBotStacks", len(args.MergeBotStacks) > 0},
		{"mergeBotProfiles", len(args.MergeBotProfiles) > 0},
		{"mergeWindowCIGateRepos", len(args.MergeWindowCIGateRepos) > 0},
		{"mergeBotRunnerGoogleServiceAccount", args.MergeBotRunnerGoogleServiceAccount != ""},
		{"natsUrl", args.NatsUrl != nil},
		{"nativeNatsUrls", len(args.NativeNatsUrls) > 0},
		{"natsSeedSecret", args.NatsSeedSecret != nil},
		{"natsAudience", args.NatsAudience != ""},
		{"ownReplyInbox", args.OwnReplyInbox},
		{"roleDelivery", args.RoleDelivery != ""},
		{"sessionDelivery", args.SessionDelivery != ""},
		{"dispatchEndpoints", args.DispatchEndpoints},
		{"listenerRoleFront", args.ListenerRoleFront != ""},
		{"listenerRoleGroup", args.ListenerRoleGroup != ""},
		{"listenerRolePrincipalPrefix", args.ListenerRolePrincipalPrefix != ""},
		{"listenerIdTokenAccount", args.ListenerIdTokenAccount != ""},
		{"listenerIdTokenAudience", args.ListenerIdTokenAudience != ""},
		{"roleFrontNamespace", args.RoleFrontNamespace != ""},
		{"roleFrontPods", len(args.RoleFrontPods) > 0},
		{"agentSecretsUrl", args.AgentSecretsUrl != ""},
		{"agentSecretsAudience", args.AgentSecretsAudience != ""},
		{"githubReadBrokerProfile", args.GitHubReadBrokerProfile != ""},
		{"githubReadRepository", args.GitHubReadRepository != ""},
		{"githubReadBrokerService", args.GitHubReadBrokerService != ""},
		{"mergeWindowContentsBrokerProfile", args.MergeWindowContentsBrokerProfile != ""},
		{"brokerUrl", args.BrokerUrl != ""},
		{"brokerProxyUrl", args.BrokerProxyUrl != ""},
		{"brokerCaConfigMap", args.BrokerCaConfigMap != ""},
		{"brokerServiceAccount", args.BrokerServiceAccount != nil},
		{"oidcAudience", args.OidcAudience != ""},
		{"oidcIssuer", args.OidcIssuer != ""},
		{"sessionMoveConsumers", len(args.SessionMoveConsumers) != 0},
		{"projectOwnerFallback", args.ProjectOwnerFallback != ""},
		{"appClientId", args.AppClientId != ""},
		{"appId", args.AppId != ""},
		{"appPrivateKeySecretName", args.AppPrivateKeySecretName != ""},
		{"appPrivateKeySecretKey", args.AppPrivateKeySecretKey != ""},
		{"githubLinkClientSecretName", args.GitHubLinkClientSecretName != ""},
		{"githubLinkClientSecretKey", args.GitHubLinkClientSecretKey != ""},
		{"verdictAppId", args.VerdictAppId != nil},
		{"mergeGroupCancels", len(args.MergeGroupCancels) > 0},
		{"cancelAppClientId", args.CancelAppClientId != ""},
		{"cancelAppId", args.CancelAppId != ""},
		{"cancelAppPrivateKeySecretName", args.CancelAppPrivateKeySecretName != ""},
		{"cancelAppPrivateKeySecretKey", args.CancelAppPrivateKeySecretKey != ""},
		{"eventStore", args.EventStore != nil},
	}, dispatchDatabaseInputs(args), []dispatchInput{
		{"databaseName", args.DatabaseName != nil},
		{"databaseUser", args.DatabaseUser != nil},
		{"databasePassword", args.DatabasePassword != nil},
		{"namespace", args.Namespace != nil},
		{"existingNamespace", args.ExistingNamespace != nil},
		{"existingCluster", args.ExistingCluster != nil},
		{"existingDatabaseInstance", args.ExistingDatabaseInstance != nil},
		{"existingNetwork", args.ExistingNetwork != nil},
		{"adoptedNetwork", args.AdoptedNetwork != nil},
		{"replicas", args.Replicas != nil},
		{"roles", args.Roles != nil},
		{"frontDoorReplicas", args.FrontDoorReplicas != nil},
		{"listenerReplicas", args.ListenerReplicas != nil},
		{"listenerAlarms", args.ListenerAlarms != nil},
		{"preStopSeconds", args.PreStopSeconds != nil},
		{"terminationGracePeriodSeconds", args.TerminationGracePeriodSeconds != nil},
		{"connectionBudget", args.ConnectionBudget != nil},
		{"natsInCluster", args.NatsInCluster != nil},
		{"natsReplicas", args.NatsReplicas != nil},
		{"streamMaxBytes", args.StreamMaxBytes != nil},
		{"streamsOperatorMade", args.StreamsOperatorMade != nil},
		{"senderMessagesPerMinute", args.SenderMessagesPerMinute != nil},
		{"senderMessageBurst", args.SenderMessageBurst != nil},
		{"signingKeyGenerations", len(args.SigningKeyGenerations) > 0},
		{"signingKeys", len(args.SigningKeys) > 0},
		{"sharedAgentToken", args.SharedAgentToken != nil},
		{"pushKeySecretName", args.PushKeySecretName != ""},
		{"pushKeySecretKey", args.PushKeySecretKey != ""},
		{"keepGeneratedPushKey", args.KeepGeneratedPushKey},
		{"listenerSharedToken", args.ListenerSharedToken != nil},
		{"appCpu", args.AppCpu != nil},
		{"appMemory", args.AppMemory != nil},
		{"proxyCpu", args.ProxyCpu != nil},
		{"proxyMemory", args.ProxyMemory != nil},
		{"appEphemeralStorage", args.AppEphemeralStorage != nil},
		{"proxyEphemeralStorage", args.ProxyEphemeralStorage != nil},
		{"pprofPort", args.PprofPort != nil},
		{"priorityClassName", args.PriorityClassName != nil},
		{"appPdbMinAvailable", args.AppPdbMinAvailable != nil},
		{"frontDoorPdbMinAvailable", args.FrontDoorPdbMinAvailable != nil},
		{"listenerPdbMinAvailable", args.ListenerPdbMinAvailable != nil},
		{"allowedNamespaces", len(args.AllowedNamespaces) > 0},
		{"azureEmbedEndpoint", args.AzureEmbedEndpoint != nil},
		{"azureEmbedDeployment", args.AzureEmbedDeployment != nil},
		{"azureEmbedHedgeDeployment", args.AzureEmbedHedgeDeployment != nil},
		{"azureEmbedKeepWarmInterval", args.AzureEmbedKeepWarmInterval != nil},
		{"azureEmbedKeepWarmDeployment", args.AzureEmbedKeepWarmDeployment != nil},
		{"azureEmbedTokensPerMinute", args.AzureEmbedTokensPerMinute != nil},
		{"azureEmbedKeySecret", args.AzureEmbedKeySecret != nil},
		{"azureRerankEndpoint", args.AzureRerankEndpoint != nil},
		{"azureRerankDeployment", args.AzureRerankDeployment != nil},
		{"rerankTimeout", args.RerankTimeout != nil},
		{"rerankEverySearch", args.RerankEverySearch != nil},
		{"azureTenantId", args.AzureTenantId != nil},
		{"azureClientId", args.AzureClientId != nil},
		{"azureFederationAudience", args.AzureFederationAudience != nil},
		{"azureChatEndpoint", args.AzureChatEndpoint != nil},
		{"azureChatDeployment", args.AzureChatDeployment != nil},
		{"azureChatApiVersion", args.AzureChatApiVersion != nil},
		{"azureChatScope", args.AzureChatScope != nil},
		{"azureChatTokensPerMinute", args.AzureChatTokensPerMinute != nil},
		{"chatEndpoint", args.ChatEndpoint != nil},
		{"chatModel", args.ChatModel != nil},
		{"chatTokenSecret", args.ChatTokenSecret != nil},
		{"webSearchKind", args.WebSearchKind != nil},
		{"webSearchEndpoint", args.WebSearchEndpoint != nil},
		{"webSearchKeySecret", args.WebSearchKeySecret != nil},
		{"consumerNames", args.ConsumerNames != ""},
		{"sourceCheck", args.SourceCheck},
		{"replaceUnderHold", args.ReplaceUnderHold},
		{"callerOwnsNetworkAdmissionAndSeedIam", args.CallerOwnsNetworkAdmissionAndSeedIam},
		{"natsSeedGrantsByUid", args.NatsSeedGrantsByUid != nil},
	})
}

func dispatchGroupSet(group []dispatchInput) bool {
	return slices.ContainsFunc(group, func(in dispatchInput) bool { return in.set })
}

func dispatchGroupClause(feature string, group []dispatchInput) string {
	unset := make([]string, 0, len(group))
	for _, in := range group {
		if !in.set {
			unset = append(unset, in.input)
		}
	}
	if len(unset) == 0 {
		return ""
	}
	return fmt.Sprintf(" (the %s inputs are set together or not at all; unset: %s)", feature, strings.Join(unset, ", "))
}

func refuseDispatchInputsWithout(endpoint, reason string, inputs []dispatchInput) error {
	for _, in := range inputs {
		if in.set {
			return core.InputErrorf(in.input, "%s is required when %s is set: %s", endpoint, in.input, reason)
		}
	}
	return nil
}

func refuseDispatchTailnetGroup(args *DispatchArgs, clause string) error {
	if !tailnetDNSNameRule.MatchString(args.TailnetDnsName) {
		return core.InputErrorf("tailnetDnsName", "tailnetDnsName %q must match %s%s", args.TailnetDnsName, tailnetDNSNameRule, clause)
	}
	if len(args.Tags) == 0 {
		return core.InputErrorf("tags", "tags: at least one tag is required%s", clause)
	}
	for i, tag := range args.Tags {
		if !tagRule.MatchString(tag) {
			return core.InputErrorf("tags", "tags[%d] %q must match %s%s", i, tag, tagRule, clause)
		}
	}
	for _, image := range []struct{ field, ref string }{
		{"tailscaleImage", args.TailscaleImage},
		{"frontDoorToolsImage", args.FrontDoorToolsImage},
	} {
		if !imageRule.MatchString(image.ref) {
			return core.InputErrorf(image.field, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>%s", image.field, image.ref, clause)
		}
	}
	switch {
	case args.TailnetAuthKey == nil && args.TailnetIdentity == nil:
		return core.InputErrorf("tailnetAuthKey", "one of tailnetAuthKey or tailnetIdentity is required%s", clause)
	case args.TailnetAuthKey != nil && args.TailnetIdentity != nil:
		return core.InputErrorf("tailnetIdentity", "tailnetAuthKey and tailnetIdentity cannot both be set%s", clause)
	}
	return checkTailnetIdentity(args.TailnetIdentity)
}

const dispatchSandboxSignInRefusal = "%s configures browser sign-in, which needs an https origin, the tailnet inputs' or publicOrigin: without either Dispatch is reached at an in-cluster http:// address, which no OAuth provider takes as a redirect origin, so no browser could sign in; unset %s, or set the tailnet inputs or publicOrigin"

func refuseDispatchSandbox(args *DispatchArgs, signInGroup []dispatchInput) error {
	for _, in := range signInGroup {
		if in.set {
			return core.InputErrorf(in.input, dispatchSandboxSignInRefusal, in.input, "the sign-in inputs")
		}
	}
	if len(args.SignInWorkspaceDomains) > 0 {
		return core.InputErrorf("signInWorkspaceDomains", dispatchSandboxSignInRefusal, "signInWorkspaceDomains", "signInWorkspaceDomains")
	}
	if err := refuseDispatchWithoutFrontDoor(args); err != nil {
		return err
	}
	if len(args.AllowedNamespaces) == 0 {
		return core.InputErrorf("allowedNamespaces", "allowedNamespaces must name at least one namespace without the tailnet inputs or publicOrigin: with no entrance its rules are the app's only ingress, and a NetworkPolicy with no rule admits nobody, so nothing could reach Dispatch at all")
	}
	return nil
}

func refuseDispatchWithoutFrontDoor(args *DispatchArgs) error {
	if args.NatsInCluster == nil || !*args.NatsInCluster {
		return core.InputErrorf("natsInCluster", "natsInCluster is required without the tailnet inputs: the pods reach a tailnet NATS hub only through the front door's SOCKS5 proxy, and no front door is built, so the hub must run in the cluster")
	}
	if args.FrontDoorReplicas != nil {
		return core.InputErrorf("frontDoorReplicas", "frontDoorReplicas sizes a front door, which is not built without the tailnet inputs: unset it, or set the tailnet inputs")
	}
	if args.FrontDoorPdbMinAvailable != nil {
		return core.InputErrorf("frontDoorPdbMinAvailable", "frontDoorPdbMinAvailable covers a front door, which is not built without the tailnet inputs: unset it, or set the tailnet inputs")
	}
	return nil
}

func refuseDispatchPublicOrigin(args *DispatchArgs, signInOn bool) (*url.URL, error) {
	origin, err := weborigin.Parse(args.PublicOrigin)
	if err != nil {
		return nil, core.InputErrorf("publicOrigin", "publicOrigin: %w", err)
	}
	if origin.Scheme != "https" {
		return nil, core.InputErrorf("publicOrigin", "publicOrigin must be an https origin: Dispatch's session cookie, browser sign-in and IAP need TLS at it, as they do at the front door's name")
	}
	if signInOn {
		if err := weborigin.GoogleRedirectHost(origin.Hostname()); err != nil {
			return nil, core.InputErrorf("publicOrigin", "publicOrigin's %w", err)
		}
	}
	return origin, nil
}

type dispatchAddress struct {
	owner  string
	origin *url.URL
}

func refuseDispatchSharedHost(input, name string, origin *url.URL, taken []dispatchAddress, why string) error {
	for _, other := range taken {
		if weborigin.SameHostName(origin, other.origin) {
			return core.InputErrorf(input, "%s's host %s is %s: %s", name, origin.Hostname(), other.owner, why)
		}
	}
	return nil
}

const dispatchOwnHost = "each address of Dispatch's needs a host of its own"

func newDispatchOriginList(input string, entries []string, googleSignIn bool, taken []dispatchAddress) ([]string, []dispatchAddress, error) {
	var origins []string
	for i, entry := range entries {
		name := fmt.Sprintf("%s[%d]", input, i)
		origin, err := weborigin.Parse(entry)
		if err != nil {
			return nil, nil, core.InputErrorf(input, "%s: %w", name, err)
		}
		if googleSignIn {
			if origin.Scheme != "https" {
				return nil, nil, core.InputErrorf(input, "%s must be an https origin with browser sign-in on: Dispatch's session cookie and the Google sign-in need TLS at each address it serves, as they do at publicOrigin", name)
			}
			if err := weborigin.GoogleRedirectHost(origin.Hostname()); err != nil {
				return nil, nil, core.InputErrorf(input, "%s's %w", name, err)
			}
		}
		if err := refuseDispatchSharedHost(input, name, origin, taken, dispatchOwnHost); err != nil {
			return nil, nil, err
		}
		taken = append(taken, dispatchAddress{owner: name + "'s", origin: origin})
		origins = append(origins, origin.String())
	}
	return origins, taken, nil
}

func newDispatchFrameOrigins(entries []string, taken []dispatchAddress) ([]string, error) {
	const input = "conversationFrameOrigins"
	var origins []string
	for i, entry := range entries {
		name := fmt.Sprintf("%s[%d]", input, i)
		origin, err := weborigin.Parse(entry)
		if err != nil {
			return nil, core.InputErrorf(input, "%s: %w", name, err)
		}
		if origin.Scheme != "https" {
			return nil, core.InputErrorf(input, "%s must be an https origin: a page served over plain HTTP may frame no page of Dispatch's", name)
		}
		if err := refuseDispatchSharedHost(input, name, origin, taken, "the input names other sites, and a page of Dispatch's own needs no setting to frame one"); err != nil {
			return nil, err
		}
		origins = append(origins, origin.String())
	}
	return origins, nil
}

func refuseDispatchTrustedProxyRanges(args *DispatchArgs) error {
	for i, cidr := range args.TrustedProxyRanges {
		prefix, err := netaddr.TrustedRange(cidr)
		switch {
		case errors.Is(err, netaddr.ErrRangeNotCIDR):
			return core.InputErrorf("trustedProxyRanges", "trustedProxyRanges[%d] %q must be a CIDR, such as 130.211.0.0/22", i, cidr)
		case errors.Is(err, netaddr.ErrRangeMapped):
			return core.InputErrorf("trustedProxyRanges", "trustedProxyRanges[%d] %q is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since Dispatch reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix, such as 130.211.0.0/22", i, cidr)
		case errors.Is(err, netaddr.ErrRangeNotNetwork):
			return core.InputErrorf("trustedProxyRanges", "trustedProxyRanges[%d] %q must be written as the network it names, %s", i, cidr, prefix.Masked())
		case errors.Is(err, netaddr.ErrRangeEveryPeer):
			return core.InputErrorf("trustedProxyRanges", "trustedProxyRanges[%d] %q trusts every peer's X-Forwarded-For, so any caller would pick the address it is logged and rate limited by: name the proxies' own ranges, such as 130.211.0.0/22", i, cidr)
		}
	}
	return nil
}

func refuseDispatchParentStatusRuleProjects(args *DispatchArgs) error {
	for i, key := range args.ParentStatusRuleProjects {
		if !dispatchProjectKey.MatchString(key) {
			return core.InputErrorf("parentStatusRuleProjects", "parentStatusRuleProjects[%d] %q is not a project key: %s", i, key, contracts.ProjectKeyRule)
		}
	}
	return nil
}

func refuseDispatchIAP(args *DispatchArgs) error {
	if args.PublicOrigin == "" {
		return core.InputErrorf("iapAudience", "iapAudience needs publicOrigin: IAP runs on the deployment's own load balancer, which serves Dispatch at that origin, and no request through the tailnet front door or into the sandbox carries IAP's signed header; set publicOrigin, or unset iapAudience")
	}
	const signIn = "%s configures Google sign-in, which iapAudience replaces: IAP signs a person in and Dispatch names them from IAP's signed header, so it runs no sign-in of its own; unset %s, or unset iapAudience"
	for _, in := range []dispatchInput{
		{"signInClientId", args.SignInClientId != ""},
		{"signInClientSecret", args.SignInClientSecret != nil},
		{"signInClientSecretName", args.SignInClientSecretName != ""},
		{"signInClientSecretKey", args.SignInClientSecretKey != ""},
	} {
		if in.set {
			return core.InputErrorf(in.input, signIn, in.input, in.input)
		}
	}
	if len(args.SignInWorkspaceDomains) > 0 {
		return core.InputErrorf("signInWorkspaceDomains", signIn, "signInWorkspaceDomains", "signInWorkspaceDomains")
	}
	if !dispatchDomainName(args.SignInDomain) {
		return core.InputErrorf("signInDomain", "signInDomain %q must be a lowercase DNS name with iapAudience: the Workspace domain whose accounts may use Dispatch, which Dispatch holds IAP's signed header's hd claim to and refuses to boot without", args.SignInDomain)
	}
	return nil
}

func refuseDispatchSignInGroup(args *DispatchArgs, clause string) error {
	if args.SignInClientId == "" {
		return core.InputErrorf("signInClientId", "signInClientId is required%s", clause)
	}
	if strings.TrimSpace(args.SignInClientId) == "" {
		return core.InputErrorf("signInClientId", "signInClientId is blank, which no Google client ID is: Dispatch trims it and refuses to boot without one%s", clause)
	}
	if !dispatchDomainName(args.SignInDomain) {
		return core.InputErrorf("signInDomain", "signInDomain %q must be a lowercase DNS name%s", args.SignInDomain, clause)
	}
	if args.SignInClientSecret == nil && args.SignInClientSecretName == "" && args.SignInClientSecretKey == "" {
		return core.InputErrorf("signInClientSecret", "signInClientSecret is required%s", clause)
	}
	return nil
}

var dispatchDomainShape = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

const maxDispatchDomainLength = 253

func dispatchDomainShaped(domain string) bool {
	return len(domain) <= maxDispatchDomainLength && dispatchDomainShape.MatchString(domain)
}

func dispatchDomainName(domain string) bool {
	return dispatchDomainShaped(strings.TrimSpace(domain))
}

func workspaceDomainRule(entry string) bool {
	entry = strings.TrimSpace(entry)
	ascii, err := idna.Lookup.ToASCII(entry)
	return err == nil && entry == strings.ToLower(entry) && dispatchDomainName(ascii)
}

func refuseDispatchWorkspaceDomains(domains []string) error {
	for i, domain := range domains {
		entry := fmt.Sprintf("signInWorkspaceDomains[%d]", i)
		if domain == "" {
			return core.InputErrorf("signInWorkspaceDomains", "%s is empty: each entry is a domain the Workspace owns", entry)
		}
		if !workspaceDomainRule(domain) {
			return core.InputErrorf("signInWorkspaceDomains", "%s %q must be a lowercase domain name that IDNA lookup takes, such as example.net or bücher.example, of two labels or more, each of at most 63 characters, and at most 253 characters in all, as Dispatch requires of each DISPATCH_SIGNIN_WORKSPACE_DOMAINS entry", entry, domain)
		}
	}
	return nil
}

var negNameRule = regexp.MustCompile(`^[a-z](?:[-a-z0-9]{0,61}[a-z0-9])?$`)

func refuseDispatchEntrance(args *DispatchArgs, frontDoor bool) error {
	for _, in := range []dispatchInput{
		{"loadBalancerSourceRanges", len(args.LoadBalancerSourceRanges) > 0},
		{"networkEndpointGroupName", args.NetworkEndpointGroupName != ""},
	} {
		if !in.set {
			continue
		}
		if args.PublicOrigin == "" {
			return core.InputErrorf(in.input, "%s needs publicOrigin: it describes the deployment's own load balancer, which serves Dispatch at that origin, and a Dispatch reached through the tailnet front door or inside its cluster has none; set publicOrigin, or unset %s", in.input, in.input)
		}
		if frontDoor {
			return core.InputErrorf(in.input, "%s is refused beside the tailnet inputs: beside the front door, the load balancer serving publicOrigin, the backend it takes and the policy admitting it are the deployment's own, and the component renders no part of them; unset %s, or unset the tailnet inputs", in.input, in.input)
		}
	}
	for i, cidr := range args.LoadBalancerSourceRanges {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return core.InputErrorf("loadBalancerSourceRanges", "loadBalancerSourceRanges[%d] %q must be a CIDR, such as 130.211.0.0/22", i, cidr)
		}
		if network.String() != cidr {
			return core.InputErrorf("loadBalancerSourceRanges", "loadBalancerSourceRanges[%d] %q must be written as the network it names, %s", i, cidr, network)
		}
		if ones, _ := network.Mask.Size(); ones == 0 {
			return core.InputErrorf("loadBalancerSourceRanges", "loadBalancerSourceRanges[%d] %q admits every address to 8766, past the load balancer and IAP alike: name the load balancer's own ranges, such as 130.211.0.0/22", i, cidr)
		}
	}
	if name := args.NetworkEndpointGroupName; name != "" && !negNameRule.MatchString(name) {
		return core.InputErrorf("networkEndpointGroupName", "networkEndpointGroupName %q must match %s, a Compute Engine resource name", name, negNameRule)
	}
	return nil
}

func refuseDispatchHostname(hostname string) error {
	if !hostnameRule.MatchString(hostname) {
		return core.InputErrorf("hostname", "hostname %q must match %s", hostname, hostnameRule)
	}
	if err := weborigin.ReservedLabel(hostname); err != nil {
		return core.InputErrorf("hostname", "hostname: %w", err)
	}
	if hostname == dispatchMergeBotRunnerAccount {
		return core.InputErrorf("hostname", "hostname %q is the merge bot runner's ServiceAccount, which the component renders in Dispatch's namespace beside the app's own ServiceAccount <hostname>: choose another hostname", hostname)
	}
	return nil
}

func refuseDispatchRegion(region string) error {
	if region == "" {
		return core.InputErrorf("region", "region is required")
	}
	return nil
}

func oidcIssuerRefusal(value string) error {
	issuers, err := oidc.ParseNamedIssuers("oidcIssuer", value)
	if err != nil {
		return core.InputErrorf("oidcIssuer", "%v: oidcIssuer is one https issuer URL, such as "+
			"https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>, or comma-separated "+
			"<name>=<such a URL> entries, one for each cluster Dispatch trusts", err)
	}
	for i, issuer := range issuers {
		switch {
		case issuerURL(issuer.URL):
		case issuer.Name == "":
			return core.InputErrorf("oidcIssuer", "oidcIssuer %q must be an https URL with a host and no user, query or fragment, such as "+
				"https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>", value)
		default:
			return core.InputErrorf("oidcIssuer", "oidcIssuer entry %d, %s, must be an https URL with a host and no user, query or fragment, such as "+
				"https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>", i+1, issuer.Name)
		}
	}
	return nil
}

func refuseDispatchSessionMoveConsumers(args *DispatchArgs) error {
	if len(args.SessionMoveConsumers) == 0 {
		return nil
	}
	const input = "sessionMoveConsumers"
	if strings.TrimSpace(args.OidcAudience) == "" {
		return core.InputErrorf(input, "sessionMoveConsumers requires oidcAudience")
	}
	issuers, err := oidc.ParseNamedIssuers("oidcIssuer", args.OidcIssuer)
	if err != nil || len(issuers) == 0 || issuers[0].Name == "" {
		return core.InputErrorf(input, "sessionMoveConsumers requires named oidcIssuer entries")
	}
	seen := make(map[string]struct{}, len(args.SessionMoveConsumers))
	for i, entry := range args.SessionMoveConsumers {
		subject, issuer, named := strings.Cut(entry, "=")
		account, prefixed := strings.CutPrefix(subject, "system:serviceaccount:")
		namespace, name, separated := strings.Cut(account, ":")
		if !named || issuer == "" || !prefixed || !separated || !dnsLabel(namespace) || !dnsSubdomain(name) {
			return core.InputErrorf(input, "sessionMoveConsumers[%d] must be system:serviceaccount:<namespace>:<name>=<issuer name>", i)
		}
		if !slices.ContainsFunc(issuers, func(held oidc.NamedIssuer) bool { return held.Name == issuer }) {
			return core.InputErrorf(input, "sessionMoveConsumers[%d] refers to an issuer name not listed in oidcIssuer", i)
		}
		if _, duplicate := seen[entry]; duplicate {
			return core.InputErrorf(input, "sessionMoveConsumers[%d] repeats a service account and issuer", i)
		}
		seen[entry] = struct{}{}
	}
	return nil
}

func refuseSharedAudiences(args *DispatchArgs, s dispatchSettings) error {
	if s.natsAudience == "" {
		return nil
	}
	azureInput := "azureFederationAudience"
	if args.AzureFederationAudience == nil {
		azureInput += " (unset, so " + defaultAzureFederationAudience + ")"
	}
	listenerURL := dispatchListenerURL(s)
	type sharedAudience struct{ input, audience string }
	others := []sharedAudience{
		{"agentSecretsAudience", s.agentSecretsAudience},
		{"the listener's own audience, " + listenerURL, listenerURL},
		{"oidcAudience", s.oidcAudience},
	}
	issuers, _ := oidc.ParseNamedIssuers("oidcIssuer", s.oidcIssuer)
	for _, issuer := range issuers {
		others = append(others, sharedAudience{"oidcIssuer, whose URL a cluster's API server takes as an audience", issuer.URL})
	}
	others = append(others, sharedAudience{azureInput, s.azure.audience})
	for _, other := range others {
		if other.audience == s.natsAudience {
			return core.InputErrorf("natsAudience", "natsAudience is also %s: a token minted for that audience would be a bearer the NATS auth service admits, "+
				"and the NATS token, which crosses every CONNECT, would be spendable wherever that audience is taken, "+
				"so give natsAudience an audience of its own", other.input)
		}
	}
	return nil
}

const gkeClusterNameRule = "must be a GKE cluster name: a lowercase letter, then lowercase letters, digits and hyphens, ending in a letter or digit, at most 40 characters"

func gkeClusterName(name string) bool {
	return len(name) <= 40 && dns1035LabelRule.MatchString(name)
}

func resolveDispatchExistingCluster(args *DispatchArgs) (*DispatchClusterArgs, error) {
	cluster := args.ExistingCluster
	if cluster == nil {
		return nil, nil
	}
	if !gkeClusterName(cluster.Name) {
		return nil, core.InputErrorf("existingCluster.name", "existingCluster.name %q %s", cluster.Name, gkeClusterNameRule)
	}
	if !clusterLocationRule.MatchString(cluster.Location) {
		return nil, core.InputErrorf("existingCluster.location",
			"existingCluster.location %q must be a region or a zone, such as us-central1 or us-central1-a", cluster.Location)
	}
	return cluster, nil
}

const rbacSecurityGroupPrefix = "gke-security-groups@"

func resolveDispatchRbacSecurityGroup(args *DispatchArgs) (string, error) {
	if args.RbacSecurityGroup == nil {
		return "", nil
	}
	if args.ExistingCluster != nil {
		return "", core.InputErrorf("rbacSecurityGroup",
			"rbacSecurityGroup configures the cluster the component makes, which existingCluster replaces with a cluster the component does not make: set the security group in the program that makes that cluster, or unset rbacSecurityGroup")
	}
	group := *args.RbacSecurityGroup
	domain, ok := strings.CutPrefix(group, rbacSecurityGroupPrefix)
	if !ok || !dispatchDomainShaped(domain) {
		return "", core.InputErrorf("rbacSecurityGroup",
			"rbacSecurityGroup %q must be gke-security-groups@ followed by a lowercase domain name of two labels or more, such as gke-security-groups@example.com: GKE takes only the group named gke-security-groups", group)
	}
	return group, nil
}

func newDispatchExistingDatabaseInstance(args *DispatchArgs) (bool, error) {
	if args.ExistingDatabaseInstance == nil {
		for _, in := range dispatchOwnInstanceRefusals(args) {
			if in.set {
				return false, core.InputErrorf(in.input, "%s: set existingDatabaseInstance, or unset %s", in.why, in.input)
			}
		}
		return false, nil
	}
	for _, in := range dispatchDatabaseInputs(args) {
		if in.set {
			return false, core.InputErrorf(in.input,
				"%s configures the Cloud SQL instance the component makes, which existingDatabaseInstance replaces: unset it, or unset existingDatabaseInstance", in.input)
		}
	}
	return true, nil
}

type dispatchOwnInstanceRefusal struct {
	input string
	set   bool
	why   string
}

func dispatchOwnInstanceRefusals(args *DispatchArgs) []dispatchOwnInstanceRefusal {
	return []dispatchOwnInstanceRefusal{
		{"databaseName", args.DatabaseName != nil,
			"databaseName names the database on the instance existingDatabaseInstance names; the instance the component makes holds Dispatch's tables in the database dispatch, which another name would replace with an empty database"},
		{"databaseUser", args.DatabaseUser != nil,
			"databaseUser names the login on the instance existingDatabaseInstance names; the instance the component makes holds the login dispatch, which owns Dispatch's tables and which another name would replace with a login that owns none"},
		{"databasePassword", args.DatabasePassword != nil,
			"databasePassword is the password of the login on the instance existingDatabaseInstance names, and the login on the instance the component makes holds the component's generated password"},
	}
}

func dispatchDatabaseIdentifier(input string, value *string) (string, error) {
	if value == nil {
		return defaultDispatchDatabase, nil
	}
	if !postgresIdentifierRule.MatchString(*value) {
		return "", core.InputErrorf(input,
			"%s %q must be a Postgres identifier: a lowercase letter, then lowercase letters, digits and underscores, at most 63 characters", input, *value)
	}
	return *value, nil
}

func resolveDispatchExistingNetwork(args *DispatchArgs) (string, error) {
	if args.ExistingNetwork == nil {
		return "", nil
	}
	switch {
	case args.ExistingCluster == nil:
		return "", core.InputErrorf("existingNetwork",
			"existingNetwork is the network the cluster existingCluster names runs on, and the component's own cluster runs on the network the component makes: set existingCluster, or unset existingNetwork")
	case args.ExistingDatabaseInstance == nil:
		return "", core.InputErrorf("existingNetwork",
			"existingNetwork leaves the component's own Cloud SQL instance no private services Connection of the component's to take its private address through: set existingDatabaseInstance, or unset existingNetwork")
	case args.RegionalNetwork != nil:
		return "", core.InputErrorf("regionalNetwork",
			"regionalNetwork shapes the network the component makes, which existingNetwork replaces with a network the component does not make: unset regionalNetwork, or unset existingNetwork")
	}
	match := existingNetworkRule.FindStringSubmatch(*args.ExistingNetwork)
	if match == nil {
		return "", core.InputErrorf("existingNetwork",
			"existingNetwork %q must be a VPC network's name, or its self link, projects/<project>/global/networks/<name>, which %s may start: a name is a lowercase letter, then lowercase letters, digits and hyphens, ending in a letter or digit, at most 63 characters",
			*args.ExistingNetwork, computeAPIPrefix)
	}
	if match[1] != "" {
		return match[1], nil
	}
	return match[2], nil
}

func resolveDispatchAdoptedNetwork(args *DispatchArgs) (*DispatchAdoptedNetworkArgs, error) {
	adopted := args.AdoptedNetwork
	if adopted == nil {
		return nil, nil
	}
	if args.ExistingNetwork != nil || args.ExistingCluster != nil || args.ExistingDatabaseInstance != nil || args.RegionalNetwork != nil {
		return nil, core.InputErrorf("adoptedNetwork",
			"adoptedNetwork requires the component's own cluster and database: unset existingNetwork, existingCluster, existingDatabaseInstance and regionalNetwork")
	}
	match := existingNetworkRule.FindStringSubmatch(adopted.Network)
	if match == nil || match[1] == "" {
		return nil, core.InputErrorf("adoptedNetwork", "adoptedNetwork.network must be a VPC's project-qualified network path or Compute self link")
	}
	project, _, _ := strings.Cut(match[1], "/global/networks/")
	subnet := strings.TrimPrefix(adopted.Subnetwork, computeAPIPrefix)
	name, ok := strings.CutPrefix(subnet, project+"/regions/"+args.Region+"/subnetworks/")
	subnetMatch := existingNetworkRule.FindStringSubmatch(name)
	if !ok || subnetMatch == nil || subnetMatch[2] == "" {
		return nil, core.InputErrorf("adoptedNetwork", "adoptedNetwork.subnetwork must be a subnet path or Compute self link in the network's project and the cluster's region")
	}
	return &DispatchAdoptedNetworkArgs{Network: match[1], Subnetwork: subnet}, nil
}

func dispatchDeletionProtection(value *bool) bool {
	if value == nil {
		return true
	}
	return *value
}

func dispatchRegionalNetwork(value *bool) bool {
	return value == nil || *value
}

func newDispatchClusterOnlySettings(args *DispatchArgs) (dispatchSettings, error) {
	if err := refuseDispatchHostname(args.Hostname); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchRegion(args.Region); err != nil {
		return dispatchSettings{}, err
	}
	regionalNetwork := dispatchRegionalNetwork(args.RegionalNetwork)
	if !regionalNetwork {
		return dispatchSettings{}, core.InputErrorf("regionalNetwork",
			"regionalNetwork false leaves the cluster clusterOnly builds no subnetwork: unset regionalNetwork")
	}
	s := dispatchSettings{
		clusterOnly: true, hostname: args.Hostname, region: args.Region,
		deletionProtection: dispatchDeletionProtection(args.DeletionProtection), regionalNetwork: regionalNetwork,
	}
	for _, in := range dispatchClusterOnlyRefusals(args) {
		if in.set {
			return dispatchSettings{}, core.InputErrorf(in.input, "%s configures Dispatch, which clusterOnly does not build: unset it, or unset clusterOnly", in.input)
		}
	}
	rbacSecurityGroup, err := resolveDispatchRbacSecurityGroup(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	s.rbacSecurityGroup = rbacSecurityGroup
	return s, nil
}

func newDispatchSettings(args *DispatchArgs) (dispatchSettings, error) {
	for _, in := range []dispatchInput{
		{"signInOutside", args.SignInOutside != nil},
		{"signInPasskey", args.SignInPasskey != nil},
		{"outsideOrigin", args.OutsideOrigin != nil},
	} {
		if in.set {
			return dispatchSettings{}, core.InputErrorf(in.input, "%s was removed: the Dispatch server never read the setting", in.input)
		}
	}
	if input, ok := dispatchSeededInput(args); ok {
		name, _, _ := strings.Cut(input, "[")
		return dispatchSettings{}, core.InputErrorf(name, "%w", core.SeedRefusal(input))
	}
	if args.ClusterOnly != nil && *args.ClusterOnly {
		return newDispatchClusterOnlySettings(args)
	}
	if err := args.ListenerAlarms.check("listenerAlarms"); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchHostname(args.Hostname); err != nil {
		return dispatchSettings{}, err
	}
	tailnetGroup, signInGroup := dispatchTailnetInputs(args, false), dispatchSignInInputs(args)
	frontDoor, signInOn := dispatchGroupSet(tailnetGroup), dispatchGroupSet(signInGroup)
	if args.IapAudience != nil {
		if err := refuseDispatchIAP(args); err != nil {
			return dispatchSettings{}, err
		}
		signInOn = false
	}
	if err := refuseDispatchEntrance(args, frontDoor); err != nil {
		return dispatchSettings{}, err
	}
	var publicOrigin string
	var servedOrigins []string
	var taken []dispatchAddress
	switch {
	case frontDoor:
		if err := refuseDispatchTailnetGroup(args, dispatchGroupClause("tailnet", tailnetGroup)); err != nil {
			return dispatchSettings{}, err
		}
		frontDoorHost := core.TailnetHostName(args.Hostname, args.TailnetDnsName)
		taken = []dispatchAddress{{owner: "the front door's", origin: &url.URL{Scheme: "https", Host: frontDoorHost}}}
		if args.PublicOrigin != "" {
			if args.IapAudience != nil {
				return dispatchSettings{}, core.InputErrorf("publicOrigin", "publicOrigin is refused beside the tailnet inputs and iapAudience: behind the IAP door a browser reaches Dispatch through IAP alone, at publicOrigin, and the front door would serve it at <hostname>.<tailnetDnsName> too, where no request carries IAP's signed header; unset publicOrigin and iapAudience, or unset the tailnet inputs")
			}
			origin, err := refuseDispatchPublicOrigin(args, signInOn)
			if err != nil {
				return dispatchSettings{}, err
			}
			if err := refuseDispatchSharedHost("publicOrigin", "publicOrigin", origin, taken, dispatchOwnHost); err != nil {
				return dispatchSettings{}, err
			}
			publicOrigin = origin.String()
			servedOrigins = []string{dispatchFrontDoorOrigin(args.Hostname, args.TailnetDnsName)}
			taken = append(taken, dispatchAddress{owner: "publicOrigin's", origin: origin})
		}
	case args.PublicOrigin != "":
		origin, err := refuseDispatchPublicOrigin(args, signInOn)
		if err != nil {
			return dispatchSettings{}, err
		}
		if err := refuseDispatchWithoutFrontDoor(args); err != nil {
			return dispatchSettings{}, err
		}
		publicOrigin = origin.String()
		taken = []dispatchAddress{{owner: "publicOrigin's", origin: origin}}
	default:
		if err := refuseDispatchSandbox(args, signInGroup); err != nil {
			return dispatchSettings{}, err
		}
		namespace := defaultDispatchNamespace
		if args.Namespace != nil {
			namespace = *args.Namespace
		}
		taken = []dispatchAddress{{owner: "the app's own Service's", origin: &url.URL{Scheme: "http", Host: clusterLocal(args.Hostname, namespace)}}}
	}
	listed, taken, err := newDispatchOriginList("servedOrigins", args.ServedOrigins, signInOn, taken)
	if err != nil {
		return dispatchSettings{}, err
	}
	servedOrigins = append(servedOrigins, listed...)
	formerOrigins, taken, err := newDispatchOriginList("formerOrigins", args.FormerOrigins, false, taken)
	if err != nil {
		return dispatchSettings{}, err
	}
	conversationFrameOrigins, err := newDispatchFrameOrigins(args.ConversationFrameOrigins, taken)
	if err != nil {
		return dispatchSettings{}, err
	}
	if signInOn {
		if err := refuseDispatchSignInGroup(args, dispatchGroupClause("sign-in", signInGroup)); err != nil {
			return dispatchSettings{}, err
		}
		if err := refuseDispatchWorkspaceDomains(args.SignInWorkspaceDomains); err != nil {
			return dispatchSettings{}, err
		}
	} else if len(args.SignInWorkspaceDomains) > 0 {
		return dispatchSettings{}, core.InputErrorf("signInWorkspaceDomains", "signInWorkspaceDomains needs browser sign-in: it names the other domains of the Google Workspace that signInDomain names, which Dispatch reads only with Google sign-in; set the sign-in inputs, or unset signInWorkspaceDomains%s",
			dispatchGroupClause("sign-in", signInGroup))
	}
	if err := refuseDispatchTrustedProxyRanges(args); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchParentStatusRuleProjects(args); err != nil {
		return dispatchSettings{}, err
	}
	for _, image := range []struct{ field, ref string }{
		{"envoyImage", args.EnvoyImage},
		{"cloudSqlProxyImage", args.CloudSqlProxyImage},
	} {
		if !imageRule.MatchString(image.ref) {
			return dispatchSettings{}, core.InputErrorf(image.field, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", image.field, image.ref)
		}
	}
	if args.MergeWindowImage != "" && !imageRule.MatchString(args.MergeWindowImage) {
		return dispatchSettings{}, core.InputErrorf("mergeWindowImage", "mergeWindowImage %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", args.MergeWindowImage)
	}
	if args.MergeBotRunnerGoogleServiceAccount != "" && !googleServiceAccountRule.MatchString(args.MergeBotRunnerGoogleServiceAccount) {
		return dispatchSettings{}, core.InputErrorf("mergeBotRunnerGoogleServiceAccount", "mergeBotRunnerGoogleServiceAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
	}
	githubRead, err := resolveDispatchGitHubRead(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeWindowRepos(args.MergeWindowRepos, args.MergeWindowImage); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeWindowQueueCaps(args.MergeWindowQueueCaps, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeWindowRunningHolderLimits(args.MergeWindowRunningHolderLimits, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeBotModes(args.MergeBotModes, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeBotGroupSizes(args.MergeBotGroupSizes, args.MergeBotModes, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchRepositoryList("mergeBotStacks", args.MergeBotStacks, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMergeBotProfiles(args.MergeBotProfiles, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchRepositoryList("mergeWindowCIGateRepos", args.MergeWindowCIGateRepos, args.MergeWindowRepos); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchRegion(args.Region); err != nil {
		return dispatchSettings{}, err
	}
	adoptedNetwork, err := resolveDispatchAdoptedNetwork(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	existingCluster, err := resolveDispatchExistingCluster(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	existingNetwork, err := resolveDispatchExistingNetwork(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	regionalNetwork := dispatchRegionalNetwork(args.RegionalNetwork)
	if !regionalNetwork && existingCluster == nil {
		return dispatchSettings{}, core.InputErrorf("regionalNetwork",
			"regionalNetwork false leaves the component's own cluster no subnetwork: set existingCluster, or unset regionalNetwork")
	}
	rbacSecurityGroup, err := resolveDispatchRbacSecurityGroup(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	existingDatabaseInstance, err := newDispatchExistingDatabaseInstance(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	databaseName, err := dispatchDatabaseIdentifier("databaseName", args.DatabaseName)
	if err != nil {
		return dispatchSettings{}, err
	}
	databaseUser, err := dispatchDatabaseIdentifier("databaseUser", args.DatabaseUser)
	if err != nil {
		return dispatchSettings{}, err
	}
	if err := core.RefuseDispatchRoleAsLogin("databaseUser", databaseUser); err != nil {
		return dispatchSettings{}, err
	}
	if args.NatsUrl == nil {
		return dispatchSettings{}, core.InputErrorf("natsUrl", "natsUrl is required")
	}
	nativeNATSURLs, err := core.DispatchNativeNATSURLs(args.NativeNatsUrls)
	if err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchNATSCredential(args); err != nil {
		return dispatchSettings{}, err
	}
	if args.AgentSecretsAudience != "" && args.AgentSecretsUrl == "" {
		return dispatchSettings{}, core.InputErrorf("agentSecretsUrl", "agentSecretsUrl is required when agentSecretsAudience is set")
	}
	agentSecretsURL := strings.TrimSuffix(args.AgentSecretsUrl, "/")
	if args.AgentSecretsUrl != "" {
		if args.AgentSecretsAudience == "" {
			return dispatchSettings{}, core.InputErrorf("agentSecretsAudience", "agentSecretsAudience is required when agentSecretsUrl is set")
		}
		parsed, err := url.Parse(agentSecretsURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
			return dispatchSettings{}, core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must be an absolute http(s) URL with no path, as Dispatch requires of DISPATCH_AGENT_SECRETS_URL (not echoed)")
		}
		if urlCarriesExtras(agentSecretsURL, parsed) {
			return dispatchSettings{}, core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must carry no user, password, query or fragment: it is rendered as a plain environment variable (not echoed)")
		}
		if githubRead.profile != "" {
			if err := refuseDispatchGitHubReadBrokerURL(agentSecretsURL, parsed); err != nil {
				return dispatchSettings{}, err
			}
		}
	}
	broker, err := resolveDispatchBroker(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchSessionMoveConsumers(args); err != nil {
		return dispatchSettings{}, err
	}
	if args.OidcIssuer != "" && args.OidcAudience == "" {
		return dispatchSettings{}, core.InputErrorf("oidcAudience", "oidcAudience is required when oidcIssuer is set")
	}
	if args.OidcIssuer != "" {
		if err := oidcIssuerRefusal(args.OidcIssuer); err != nil {
			return dispatchSettings{}, err
		}
	}
	if err := core.RefuseDispatchProjectOwnerFallback(args.ProjectOwnerFallback); err != nil {
		return dispatchSettings{}, err
	}
	var appSet, appMissing []string
	for _, in := range []struct{ input, value string }{
		{"appClientId", args.AppClientId},
		{"appId", args.AppId},
		{"appPrivateKeySecretName", args.AppPrivateKeySecretName},
		{"appPrivateKeySecretKey", args.AppPrivateKeySecretKey},
	} {
		if in.value != "" {
			appSet = append(appSet, in.input)
		} else {
			appMissing = append(appMissing, in.input)
		}
	}
	if len(appSet) > 0 && len(appMissing) > 0 {
		return dispatchSettings{}, core.InputErrorf(appMissing[0], "%s required when %s is set: appClientId, appId, appPrivateKeySecretName and appPrivateKeySecretKey are set together or not at all",
			strings.Join(appMissing, ", "), appSet[0])
	}
	if len(appSet) > 0 {
		if id, err := strconv.ParseUint(args.AppId, 10, 64); err != nil || id == 0 || id > math.MaxInt64 {
			return dispatchSettings{}, core.InputErrorf("appId", "appId must be the GitHub App's numeric ID: digits only, from 1 to 9223372036854775807 (not echoed)")
		}
		if !dnsSubdomain(args.AppPrivateKeySecretName) {
			return dispatchSettings{}, core.InputErrorf("appPrivateKeySecretName", "appPrivateKeySecretName %q must be a DNS subdomain", args.AppPrivateKeySecretName)
		}
		if !isSecretKey(args.AppPrivateKeySecretKey) {
			return dispatchSettings{}, core.InputErrorf("appPrivateKeySecretKey", "appPrivateKeySecretKey %q must match %s", args.AppPrivateKeySecretKey, secretKeyRule)
		}
	}
	githubLink := dispatchSecretKey{args.GitHubLinkClientSecretName, args.GitHubLinkClientSecretKey}
	if githubLink.name != "" && githubLink.key != "" && args.AppClientId == "" {
		return dispatchSettings{}, core.InputErrorf("githubLinkClientSecretName", "githubLinkClientSecretName and githubLinkClientSecretKey need appClientId: the GitHub link uses the App's client ID")
	}
	if err := refuseDispatchSecretKey("githubLinkClientSecretName", "githubLinkClientSecretKey", githubLink); err != nil {
		return dispatchSettings{}, err
	}
	if args.VerdictAppId != nil {
		if len(appSet) == 0 && githubRead.profile == "" {
			return dispatchSettings{}, core.InputErrorf("verdictAppId", "verdictAppId requires the primary GitHub App or a broker-backed GitHub reader")
		}
		id := *args.VerdictAppId
		if strings.TrimSpace(id) == "" {
			return dispatchSettings{}, core.InputErrorf("verdictAppId", "verdictAppId is blank: give the verdict App's id, or leave it out")
		}
		if _, err := strconv.ParseInt(id, 10, 64); err != nil || !contracts.IsGithubAppID(id) {
			return dispatchSettings{}, core.InputErrorf("verdictAppId", "verdictAppId must be a GitHub App id from 1 through 9223372036854775807 with no leading zero")
		}
	}
	mergeGroupCancel, err := resolveDispatchMergeGroupCancel(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	azure, err := newDispatchAzure(args)
	if err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchEventStore(args.EventStore); err != nil {
		return dispatchSettings{}, err
	}
	answerer, err := newDispatchAnswerer(args, azure.keyless)
	if err != nil {
		return dispatchSettings{}, err
	}
	webSearch, err := newDispatchWebSearch(args)
	if err != nil {
		return dispatchSettings{}, err
	}

	s := dispatchSettings{
		frontDoor:       frontDoor,
		signInOn:        signInOn,
		hostname:        args.Hostname,
		tailnetDNSName:  args.TailnetDnsName,
		region:          args.Region,
		tags:            args.Tags,
		databaseVersion: defaultDispatchDatabaseVersion,
		databaseTier:    defaultDispatchDatabaseTier,
		namespace:       defaultDispatchNamespace,
		existingCluster: existingCluster,
	}
	s.existingDatabaseInstance = existingDatabaseInstance
	s.databaseName, s.databaseUser = databaseName, databaseUser
	s.existingNetwork = existingNetwork
	s.adoptedNetwork = adoptedNetwork
	s.regionalNetwork = regionalNetwork
	s.rbacSecurityGroup = rbacSecurityGroup
	s.images.envoy = args.EnvoyImage
	s.images.tailscale = args.TailscaleImage
	s.images.proxy = args.CloudSqlProxyImage
	s.images.tools = args.FrontDoorToolsImage
	s.signIn.clientID = args.SignInClientId
	s.signIn.domain = strings.TrimSpace(args.SignInDomain)
	s.migrateStep = args.MigrateStep
	if s.migrateDeadlineSeconds, err = newDispatchMigrateDeadline(args); err != nil {
		return dispatchSettings{}, err
	}
	s.parentStatusRuleProjects = args.ParentStatusRuleProjects
	s.issueCreateScope = args.IssueCreateScope
	s.requireOutsideTaskArchitectSession = args.RequireOutsideTaskArchitectSession
	s.forwardMergeManualResults = args.ForwardMergeManualResults
	if s.issueCreateOutageProjects, err = dispatchOutageIssueProjects(args.IssueCreateOutageProjects); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMeaning(args); err != nil {
		return dispatchSettings{}, err
	}
	s.meaningGraphBuildMemory, s.meaningGraphBuildCPUs, s.meaningGraphBuildWorkers = args.MeaningGraphBuildMemory, args.MeaningGraphBuildCpus, args.MeaningGraphBuildWorkers
	s.meaningVectorArms, s.meaningPrewarmScope, s.meaningPrewarmSessions = args.MeaningVectorArms, args.MeaningPrewarmScope, args.MeaningPrewarmSessions
	s.meaningSlots = args.MeaningSlots
	if s.legionStateTokens, s.legionStateTokenURLs, err = dispatchLegionStateTokens(args.LegionStateTokens); err != nil {
		return dispatchSettings{}, err
	}
	if len(args.SignInWorkspaceDomains) > 0 {
		s.signInWorkspaceDomains = make([]string, len(args.SignInWorkspaceDomains))
		for i, domain := range args.SignInWorkspaceDomains {
			s.signInWorkspaceDomains[i] = strings.TrimSpace(domain)
		}
	}
	s.publicOrigin = publicOrigin
	s.servedOrigins = servedOrigins
	s.formerOrigins = formerOrigins
	s.trustedProxyRanges = slices.Clone(args.TrustedProxyRanges)
	s.conversationFrameOrigins = conversationFrameOrigins
	s.iap = args.IapAudience != nil
	s.agentSecretsURL = agentSecretsURL
	s.agentSecretsAudience = args.AgentSecretsAudience
	s.githubRead = githubRead
	s.broker = broker
	s.nativeNATSURLs = nativeNATSURLs
	s.natsAudience = args.NatsAudience
	s.ownReplyInbox = args.OwnReplyInbox
	switch args.RoleDelivery {
	case "", "listener":
	case "service":
		s.roleService = true
	default:
		return dispatchSettings{}, core.InputErrorf("roleDelivery", "roleDelivery %q must be listener or service", args.RoleDelivery)
	}
	switch args.SessionDelivery {
	case "", "listener":
	case "envoy":
		s.sessionsOverEnvoy = true
	default:
		return dispatchSettings{}, core.InputErrorf("sessionDelivery", "sessionDelivery %q must be listener or envoy", args.SessionDelivery)
	}
	if args.DispatchEndpoints && args.NatsAudience == "" {
		return dispatchSettings{}, core.InputErrorf("dispatchEndpoints", "dispatchEndpoints needs natsAudience: "+
			"only the login that natsAudience gives the listener may read which projects are private, and the endpoints do not start without that list")
	}
	s.dispatchEndpoints = args.DispatchEndpoints
	front, roleFrontEnv, err := listenerRoleFront(roleFrontInput{"listenerRoleFront", args.ListenerRoleFront},
		roleFrontInput{"listenerRoleGroup", args.ListenerRoleGroup}, roleFrontInput{"listenerRolePrincipalPrefix", args.ListenerRolePrincipalPrefix})
	if err != nil {
		return dispatchSettings{}, err
	}
	s.listenerRoleFront = roleFrontEnv
	if s.listenerIDToken, err = dispatchListenerIDTokenOf(args, front.Enforced()); err != nil {
		return dispatchSettings{}, err
	}
	s.callerOwnsNetworkAdmissionAndSeedIam = args.CallerOwnsNetworkAdmissionAndSeedIam
	s.natsSeedGrantsByName = s.natsAudience == "" && !s.callerOwnsNetworkAdmissionAndSeedIam
	s.natsSeedGrantsByUID = s.natsSeedGrantsByName && (args.NatsSeedGrantsByUid == nil || *args.NatsSeedGrantsByUid)
	s.oidcAudience = args.OidcAudience
	s.oidcIssuer = args.OidcIssuer
	s.sessionMoveConsumers = strings.Join(args.SessionMoveConsumers, " ")
	s.projectOwnerFallback = args.ProjectOwnerFallback
	s.appClientID = args.AppClientId
	s.appID = args.AppId
	s.appKeySecretName = args.AppPrivateKeySecretName
	s.appKeySecretKey = args.AppPrivateKeySecretKey
	s.githubLinkClientSecretName = args.GitHubLinkClientSecretName
	s.githubLinkClientSecretKey = args.GitHubLinkClientSecretKey
	if args.VerdictAppId != nil {
		s.verdictAppID = *args.VerdictAppId
	}
	s.mergeGroupCancel = mergeGroupCancel
	s.azure = azure
	s.eventStore = args.EventStore != nil
	s.answerer = answerer
	s.webSearch = webSearch
	if args.DatabaseVersion != nil {
		if *args.DatabaseVersion == "" {
			return dispatchSettings{}, core.InputErrorf("databaseVersion", "databaseVersion is empty; leave it unset for %s", defaultDispatchDatabaseVersion)
		}
		majorText, postgres := strings.CutPrefix(*args.DatabaseVersion, "POSTGRES_")
		major, err := strconv.ParseUint(majorText, 10, 64)
		if !postgres || err != nil || major < 17 || majorText[0] == '0' {
			return dispatchSettings{}, core.InputErrorf("databaseVersion", "databaseVersion %q cannot take cloudsql.enable_pg_textsearch, which the component sets on its instance. "+
				"Dispatch ranks keyword search with the extension that this flag loads, which Cloud SQL offers on POSTGRES_17 and later. "+
				"Set POSTGRES_17 or later (a major-version upgrade of an existing instance), or leave it unset for %s",
				*args.DatabaseVersion, defaultDispatchDatabaseVersion)
		}
		s.databaseVersion = *args.DatabaseVersion
	}
	if args.DatabaseTier != nil {
		if *args.DatabaseTier == "" {
			return dispatchSettings{}, core.InputErrorf("databaseTier", "databaseTier is empty; leave it unset for %s", defaultDispatchDatabaseTier)
		}
		s.databaseTier = *args.DatabaseTier
	}
	s.databaseAvailabilityType = dispatchAvailabilityZonal
	if args.DatabaseAvailabilityType != nil {
		switch availability := *args.DatabaseAvailabilityType; availability {
		case dispatchAvailabilityZonal, dispatchAvailabilityRegional:
			s.databaseAvailabilityType = availability
		default:
			return dispatchSettings{}, core.InputErrorf("databaseAvailabilityType", "databaseAvailabilityType %q must be %s or %s; leave it unset for %s",
				availability, dispatchAvailabilityZonal, dispatchAvailabilityRegional, dispatchAvailabilityZonal)
		}
	}
	s.deletionProtection = dispatchDeletionProtection(args.DeletionProtection)
	if args.Roles != nil {
		switch {
		case len(args.Roles) == 0:
			return dispatchSettings{}, core.InputErrorf("roles", "roles must contain at least one entry. Omit roles for a single Deployment with the server's default roles")
		case args.Replicas != nil:
			return dispatchSettings{}, core.InputErrorf("roles", "roles cannot be set with top-level replicas. Set replicas or autoscaler on each entry instead")
		case args.AppPdbMinAvailable != nil:
			return dispatchSettings{}, core.InputErrorf("roles", "roles cannot be set with top-level appPdbMinAvailable. Set pdbMinAvailable on each entry that needs a budget")
		}
	}
	if s.replicas, err = dispatchReplicas("replicas", args.Replicas, defaultDispatchReplicas); err != nil {
		return dispatchSettings{}, err
	}
	if s.frontDoorReplicas, err = dispatchReplicas("frontDoorReplicas", args.FrontDoorReplicas, defaultDispatchFrontDoorReplicas); err != nil {
		return dispatchSettings{}, err
	}
	if s.listenerReplicas, err = dispatchReplicas("listenerReplicas", args.ListenerReplicas, defaultDispatchListenerReplicas); err != nil {
		return dispatchSettings{}, err
	}
	s.natsInCluster = args.NatsInCluster != nil && *args.NatsInCluster
	if args.NatsReplicas != nil {
		replicas := *args.NatsReplicas
		switch {
		case replicas < 1:
			return dispatchSettings{}, core.InputErrorf("natsReplicas", "natsReplicas %d is below 1; leave it unset for one copy", replicas)
		case replicas > bus.MaxReplicas:
			return dispatchSettings{}, core.InputErrorf("natsReplicas", "natsReplicas %d is above %d, the most copies NATS keeps", replicas, bus.MaxReplicas)
		}
		s.natsReplicas = replicas
	}
	if args.StreamMaxBytes != nil {
		if limit := *args.StreamMaxBytes; limit < 1 {
			return dispatchSettings{}, core.InputErrorf("streamMaxBytes", "streamMaxBytes %d is below 1; leave it unset for no limit", limit)
		}
		s.streamMaxBytes = *args.StreamMaxBytes
	}
	s.streamsOperatorMade = args.StreamsOperatorMade != nil && *args.StreamsOperatorMade
	if s.senderMessagesPerMinute, s.senderMessageBurst, err = core.CheckSenderLimit("", args.SenderMessagesPerMinute, args.SenderMessageBurst); err != nil {
		return dispatchSettings{}, err
	}
	if err := core.CheckConsumerNames("consumerNames", args.ConsumerNames); err != nil {
		return dispatchSettings{}, err
	}
	s.consumerNames, s.replaceUnderHold = args.ConsumerNames, args.ReplaceUnderHold
	s.sourceCheck = args.SourceCheck
	if err := s.setDispatchSecretKeys(args); err != nil {
		return dispatchSettings{}, err
	}
	if s.appResources, err = newDispatchAppResources(args); err != nil {
		return dispatchSettings{}, err
	}
	if s.roles, err = newDispatchRoles(args.Roles, s); err != nil {
		return dispatchSettings{}, err
	}
	if err := refuseDispatchMeaningSlotConnections(s); err != nil {
		return dispatchSettings{}, err
	}
	if s.pprofPort, err = newDispatchPprofPort(args); err != nil {
		return dispatchSettings{}, err
	}
	if s.preStopSeconds, s.graceSeconds, err = newDispatchDrain(args); err != nil {
		return dispatchSettings{}, err
	}
	if s.connectionBudgets, err = newDispatchConnectionBudget(args.ConnectionBudget, s); err != nil {
		return dispatchSettings{}, err
	}
	if s.disruption, err = newDispatchDisruption(args, s.replicas, s.frontDoorReplicas, s.listenerReplicas); err != nil {
		return dispatchSettings{}, err
	}
	s.existingNamespace = args.ExistingNamespace != nil && *args.ExistingNamespace
	if args.Namespace != nil {
		if !dnsLabel(*args.Namespace) {
			return dispatchSettings{}, core.InputErrorf("namespace", "namespace %q must be a DNS label", *args.Namespace)
		}
		s.namespace = *args.Namespace
	}
	if s.listenerFront, err = listenerRoleFrontPeer("", "listenerRoleFront", front.Enforced(), args.RoleFrontNamespace, args.RoleFrontPods, s.namespace); err != nil {
		return dispatchSettings{}, err
	}
	for i, namespace := range args.AllowedNamespaces {
		if !dnsLabel(namespace) {
			return dispatchSettings{}, core.InputErrorf("allowedNamespaces", "allowedNamespaces[%d] %q must be a DNS label", i, namespace)
		}
	}
	if err := refuseSharedAudiences(args, s); err != nil {
		return dispatchSettings{}, err
	}
	return s, nil
}

type dispatchMergeGroupCancel struct {
	workflows                   []string
	appClientID, appID          string
	keySecretName, keySecretKey string
}

var dispatchWorkflowFileRule = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,250}\.ya?ml$`)

const dispatchWorkflowFileText = `a file name ending in .yaml or .yml, of letters, digits, "_", "." and "-", starting with neither "." nor "-", with at most 251 characters before that ending`

func resolveDispatchMergeGroupCancel(args *DispatchArgs) (dispatchMergeGroupCancel, error) {
	for i, given := range args.MergeGroupCancels {
		entry := strings.TrimSpace(given)
		if entry == "" {
			return dispatchMergeGroupCancel{}, core.InputErrorf("mergeGroupCancels", "mergeGroupCancels[%d] is blank: give <owner>/<repo>/<workflow file>, such as acme/widgets/ci.yaml, or leave the entry out", i)
		}
		if strings.Count(entry, "/") != 2 {
			return dispatchMergeGroupCancel{}, core.InputErrorf("mergeGroupCancels", "mergeGroupCancels[%d] %q must be <owner>/<repo>/<workflow file>, such as acme/widgets/ci.yaml", i, given)
		}
		cut := strings.LastIndexByte(entry, '/')
		repo, workflow := entry[:cut], entry[cut+1:]
		if err := dispatchsettings.CheckRepo(strings.ToLower(repo)); err != nil {
			return dispatchMergeGroupCancel{}, core.InputErrorf("mergeGroupCancels", "mergeGroupCancels[%d] %q: repository %q %v", i, given, repo, err)
		}
		if !dispatchWorkflowFileRule.MatchString(workflow) {
			return dispatchMergeGroupCancel{}, core.InputErrorf("mergeGroupCancels", "mergeGroupCancels[%d] %q: workflow %q must be %s", i, given, workflow, dispatchWorkflowFileText)
		}
	}
	const cancelApp = "cancelAppClientId, cancelAppId, cancelAppPrivateKeySecretName and cancelAppPrivateKeySecretKey"
	var set, missing []string
	for _, in := range []struct{ input, value string }{
		{"cancelAppClientId", args.CancelAppClientId},
		{"cancelAppId", args.CancelAppId},
		{"cancelAppPrivateKeySecretName", args.CancelAppPrivateKeySecretName},
		{"cancelAppPrivateKeySecretKey", args.CancelAppPrivateKeySecretKey},
	} {
		if strings.TrimSpace(in.value) != "" {
			set = append(set, in.input)
		} else {
			missing = append(missing, in.input)
		}
	}
	switch {
	case len(set) == 0 && len(args.MergeGroupCancels) > 0:
		return dispatchMergeGroupCancel{}, core.InputErrorf("mergeGroupCancels", "mergeGroupCancels needs the cancel App, a GitHub App of its own whose key alone cancels the runs it names: set %s, or leave mergeGroupCancels out", cancelApp)
	case len(set) == 0:
		return dispatchMergeGroupCancel{}, nil
	case len(missing) > 0:
		return dispatchMergeGroupCancel{}, core.InputErrorf(missing[0], "%s required when %s is set: %s are set together or not at all",
			strings.Join(missing, ", "), set[0], cancelApp)
	}
	if id, err := strconv.ParseInt(strings.TrimSpace(args.CancelAppId), 10, 64); err != nil || id <= 0 {
		return dispatchMergeGroupCancel{}, core.InputErrorf("cancelAppId", "cancelAppId must be the cancel GitHub App's numeric ID: a decimal number from 1 to 9223372036854775807, as Dispatch reads DISPATCH_CANCEL_APP_ID (not echoed)")
	}
	if !dnsSubdomain(args.CancelAppPrivateKeySecretName) {
		return dispatchMergeGroupCancel{}, core.InputErrorf("cancelAppPrivateKeySecretName", "cancelAppPrivateKeySecretName %q must be a DNS subdomain", args.CancelAppPrivateKeySecretName)
	}
	if !isSecretKey(args.CancelAppPrivateKeySecretKey) {
		return dispatchMergeGroupCancel{}, core.InputErrorf("cancelAppPrivateKeySecretKey", "cancelAppPrivateKeySecretKey %q must match %s", args.CancelAppPrivateKeySecretKey, secretKeyRule)
	}
	return dispatchMergeGroupCancel{
		workflows:     slices.Clone(args.MergeGroupCancels),
		appClientID:   args.CancelAppClientId,
		appID:         args.CancelAppId,
		keySecretName: args.CancelAppPrivateKeySecretName,
		keySecretKey:  args.CancelAppPrivateKeySecretKey,
	}, nil
}

func dnsLabel(value string) bool {
	return len(value) <= 63 && namespaceRule.MatchString(value)
}

func dnsSubdomain(value string) bool {
	if value == "" || len(value) > 253 {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if !dnsLabel(label) {
			return false
		}
	}
	return true
}

func podPriorityClass(input string, name *string) (string, error) {
	if name == nil {
		return "", nil
	}
	switch {
	case *name == "":
		return "", core.InputErrorf(input, "%s is empty; leave it unset for no priority class", input)
	case !dnsSubdomain(*name):
		return "", core.InputErrorf(input, "%s %q must be a DNS subdomain, the shape of a PriorityClass's name", input, *name)
	case strings.HasPrefix(*name, "system-"):
		return "", core.InputErrorf(input, "%s %q is a class Kubernetes reserves for its own system components (the system- prefix); name a PriorityClass of your own", input, *name)
	}
	return *name, nil
}

func newDispatchPprofPort(args *DispatchArgs) (int, error) {
	if args.PprofPort == nil {
		return 0, nil
	}
	port := *args.PprofPort
	switch {
	case port < 1 || port > 65535:
		return 0, core.InputErrorf("pprofPort", "pprofPort %d must be a port number 1-65535; leave it unset for no profiler", port)
	case port == 8766:
		return 0, core.InputErrorf("pprofPort", "pprofPort %d is envoy-dispatch's own port; choose another, such as 6060", port)
	case port == 5432:
		return 0, core.InputErrorf("pprofPort", "pprofPort %d is the cloud-sql-proxy sidecar's port in the same pod; choose another, such as 6060", port)
	}
	return port, nil
}

func newDispatchDrain(args *DispatchArgs) (preStop, grace int, err error) {
	preStop, grace = defaultDispatchPreStopSeconds, defaultDispatchGraceSeconds
	if args.PreStopSeconds != nil {
		preStop = *args.PreStopSeconds
		switch {
		case preStop < 1:
			return 0, 0, core.InputErrorf("preStopSeconds", "preStopSeconds %d is below 1: envoy-dispatch keeps answering for this wait while its pod's removal from routing reaches every proxy, and with none a request still sent there gets 503 NOT_READY, or no answer once the server has exited; leave it unset for %d", preStop, defaultDispatchPreStopSeconds)
		case preStop > math.MaxInt-dispatchStopGraceSeconds:
			return 0, 0, core.InputErrorf("preStopSeconds", "preStopSeconds %d overflows a count of seconds once the %d seconds envoy-dispatch's shutdown takes are added to it, so no grace period could hold it; leave it unset for %d", preStop, dispatchStopGraceSeconds, defaultDispatchPreStopSeconds)
		}
	}
	if args.TerminationGracePeriodSeconds != nil {
		grace = *args.TerminationGracePeriodSeconds
	}
	if least := preStop + dispatchStopGraceSeconds; grace < least {
		return 0, 0, core.InputErrorf("terminationGracePeriodSeconds", "terminationGracePeriodSeconds %d is under %d, preStopSeconds %d plus the %d seconds envoy-dispatch's shutdown takes: the kubelet spends the wait and then the shutdown inside the one grace period, so it would kill the server mid-shutdown with a write still waiting on a lock; set terminationGracePeriodSeconds to at least %d, or leave both unset for %d and %d",
			grace, least, preStop, dispatchStopGraceSeconds, least, defaultDispatchPreStopSeconds, defaultDispatchGraceSeconds)
	}
	return preStop, grace, nil
}

func newDispatchMigrateDeadline(args *DispatchArgs) (int, error) {
	if args.MigrateDeadlineSeconds == nil {
		return defaultDispatchMigrateDeadlineSeconds, nil
	}
	seconds := *args.MigrateDeadlineSeconds
	if !args.MigrateStep {
		return 0, core.InputErrorf("migrateDeadlineSeconds", "migrateDeadlineSeconds is set without migrateStep: it bounds the migrate Job, which only migrateStep renders, so it would change nothing; set migrateStep or leave it unset")
	}
	if seconds < dispatchMigrateDeadlineFloorSeconds {
		return 0, core.InputErrorf("migrateDeadlineSeconds", "migrateDeadlineSeconds %d is below %d: the migrate Job's deadline counts its pod's start, the wait for a node, the image pull and the proxy sidecar's start, so a shorter one can end the Job before envoy-dispatch migrate runs; leave it unset for %d", seconds, dispatchMigrateDeadlineFloorSeconds, defaultDispatchMigrateDeadlineSeconds)
	}
	if ceiling := math.MaxInt64 / int64(time.Second); int64(seconds) > ceiling {
		return 0, core.InputErrorf("migrateDeadlineSeconds", "migrateDeadlineSeconds %d is above %d, the longest wait Pulumi's engine reads as a duration, so the apply would refuse the Job's wait; leave it unset for %d", seconds, ceiling, defaultDispatchMigrateDeadlineSeconds)
	}
	return seconds, nil
}

func newDispatchSigningKeyGenerations(args *DispatchArgs) ([]int, error) {
	if len(args.SigningKeyGenerations) == 0 {
		return []int{0}, nil
	}
	for i, generation := range args.SigningKeyGenerations {
		switch {
		case generation < 0:
			return nil, core.InputErrorf("signingKeyGenerations", "signingKeyGenerations[%d] is generation %d, which names no resource: a generation is 0, the key a running deployment already holds, or a number above it", i, generation)
		case slices.Contains(args.SigningKeyGenerations[:i], generation):
			return nil, core.InputErrorf("signingKeyGenerations", "signingKeyGenerations[%d] repeats generation %d, which would render the same key twice; the server refuses a repeated DISPATCH_SIGNING_KEY entry at boot", i, generation)
		}
	}
	return args.SigningKeyGenerations, nil
}

func dispatchReplicas(input string, value *int, fallback int) (int, error) {
	if value == nil {
		return fallback, nil
	}
	if *value < minDispatchReplicas {
		return 0, core.InputErrorf(input, "%s %d must be at least %d", input, *value, minDispatchReplicas)
	}
	return *value, nil
}

type dispatchDisruption struct {
	priorityClass                                string
	appPDBMinAvailable, frontDoorPDBMinAvailable int
	listenerPDBMinAvailable                      int
}

func newDispatchDisruption(args *DispatchArgs, replicas, frontDoorReplicas, listenerReplicas int) (dispatchDisruption, error) {
	var d dispatchDisruption
	var err error
	if d.priorityClass, err = podPriorityClass("priorityClassName", args.PriorityClassName); err != nil {
		return dispatchDisruption{}, err
	}
	for _, budget := range []struct {
		input, replicasInput string
		value                *int
		replicas             int
		into                 *int
	}{
		{"appPdbMinAvailable", "replicas", args.AppPdbMinAvailable, replicas, &d.appPDBMinAvailable},
		{"frontDoorPdbMinAvailable", "frontDoorReplicas", args.FrontDoorPdbMinAvailable, frontDoorReplicas, &d.frontDoorPDBMinAvailable},
		{"listenerPdbMinAvailable", "listenerReplicas", args.ListenerPdbMinAvailable, listenerReplicas, &d.listenerPDBMinAvailable},
	} {
		if budget.value == nil {
			continue
		}
		if *budget.value < 1 || *budget.value > budget.replicas {
			return dispatchDisruption{}, core.InputErrorf(budget.input, "%s %d must be from 1 to %s (%d); leave it unset for no PodDisruptionBudget",
				budget.input, *budget.value, budget.replicasInput, budget.replicas)
		}
		*budget.into = *budget.value
	}
	return d, nil
}

type dispatchAppResources struct {
	appCPU, appMemory, proxyCPU, proxyMemory   string
	appEphemeralStorage, proxyEphemeralStorage string
}

func newDispatchAppResources(args *DispatchArgs) (dispatchAppResources, error) {
	resources, err := newDispatchCPUAndMemory("appCpu", "appMemory", args.AppCpu, args.AppMemory, args.ProxyCpu, args.ProxyMemory)
	if err != nil {
		return dispatchAppResources{}, err
	}
	resources.appEphemeralStorage, resources.proxyEphemeralStorage, err = newDispatchEphemeralStorage(args)
	if err != nil {
		return dispatchAppResources{}, err
	}
	return resources, nil
}

func newDispatchCPUAndMemory(appCPUName, appMemoryName string, appCPUInput, appMemoryInput, proxyCPUInput, proxyMemoryInput *string) (dispatchAppResources, error) {
	cpu, appCPU, err := appQuantity(appCPUName, appCPUInput, defaultDispatchAppCPU, "1, 1500m or 2")
	if err != nil {
		return dispatchAppResources{}, err
	}
	memory, appMemory, err := appQuantity(appMemoryName, appMemoryInput, defaultDispatchAppMemory, "4Gi or 6144Mi")
	if err != nil {
		return dispatchAppResources{}, err
	}
	proxyCPU, proxyCPUValue, err := appQuantity("proxyCpu", proxyCPUInput, defaultDispatchProxyCPU, "1, 1500m or 2")
	if err != nil {
		return dispatchAppResources{}, err
	}
	proxyMemory, proxyMemoryValue, err := appQuantity("proxyMemory", proxyMemoryInput, defaultDispatchProxyMemory, "2Gi or 1536Mi")
	if err != nil {
		return dispatchAppResources{}, err
	}
	podCPU := new(big.Rat).Add(appCPU, proxyCPUValue)
	podMemory := new(big.Rat).Add(appMemory, proxyMemoryValue)
	cpuInput := podSizeInput(appCPUName, "proxyCpu", appCPUInput != nil, proxyCPUInput != nil)
	memoryInput := podSizeInput(appMemoryName, "proxyMemory", appMemoryInput != nil, proxyMemoryInput != nil)
	if podCPU.Cmp(autopilotPodMinCPU) < 0 {
		return dispatchAppResources{}, core.InputErrorf(cpuInput, "%s %q and proxyCpu %q must make at least %s together: below it Autopilot raises the app pod's request, since the pod carries pod anti-affinity (and safe-to-evict when no budget covers it)",
			appCPUName, cpu, proxyCPU, milliCPU(autopilotPodMinCPU))
	}
	if podCPU.Cmp(autopilotPodMaxCPU) > 0 {
		return dispatchAppResources{}, core.InputErrorf(cpuInput, "%s %q and proxyCpu %q must make at most %s CPU together: Autopilot rejects an app pod that requests more",
			appCPUName, cpu, proxyCPU, autopilotPodMaxCPU.RatString())
	}
	if podMemory.Cmp(autopilotPodMinMemory) < 0 {
		return dispatchAppResources{}, core.InputErrorf(memoryInput, "%s %q and proxyMemory %q must make at least %s together: below it Autopilot raises the app pod's request, since the pod carries pod anti-affinity (and safe-to-evict when no budget covers it)",
			appMemoryName, memory, proxyMemory, mebibytes(autopilotPodMinMemory))
	}
	if podMemory.Cmp(autopilotPodMaxMemory) > 0 {
		return dispatchAppResources{}, core.InputErrorf(memoryInput, "%s %q and proxyMemory %q must make at most 110Gi together: Autopilot rejects an app pod that requests more",
			appMemoryName, memory, proxyMemory)
	}
	gibPerCPU := new(big.Rat).Quo(podMemory, podCPU)
	gibPerCPU.Quo(gibPerCPU, new(big.Rat).SetInt64(1<<30))
	if gibPerCPU.Cmp(autopilotMinGiBPerCPU) < 0 || gibPerCPU.Cmp(autopilotMaxGiBPerCPU) > 0 {
		smaller := cpuInput
		if gibPerCPU.Cmp(autopilotMinGiBPerCPU) < 0 {
			smaller = memoryInput
		}
		return dispatchAppResources{}, core.InputErrorf(smaller, "%s %q, %s %q, proxyCpu %q and proxyMemory %q: the app pod must hold between 1 and 6.5 GiB of memory per CPU, or Autopilot raises the smaller of the two",
			appCPUName, cpu, appMemoryName, memory, proxyCPU, proxyMemory)
	}
	return dispatchAppResources{appCPU: cpu, appMemory: memory, proxyCPU: proxyCPU, proxyMemory: proxyMemory}, nil
}

func podSizeInput(app, proxy string, appSet, proxySet bool) string {
	if proxySet && !appSet {
		return proxy
	}
	return app
}

func newDispatchEphemeralStorage(args *DispatchArgs) (app, proxy string, err error) {
	resolve := func(input string, value *string) (rendered, named string, quantity *big.Rat, err error) {
		if value == nil {
			quantity, _ = quantityValue(autopilotDefaultEphemeralStorage)
			return "", fmt.Sprintf("%s unset (Autopilot's %s)", input, autopilotDefaultEphemeralStorage), quantity, nil
		}
		rendered, quantity, err = appQuantity(input, value, "Autopilot's default of "+autopilotDefaultEphemeralStorage, "4Gi or 4096Mi")
		return rendered, fmt.Sprintf("%s %q", input, rendered), quantity, err
	}
	app, appNamed, appValue, err := resolve("appEphemeralStorage", args.AppEphemeralStorage)
	if err != nil {
		return "", "", err
	}
	proxy, proxyNamed, proxyValue, err := resolve("proxyEphemeralStorage", args.ProxyEphemeralStorage)
	if err != nil {
		return "", "", err
	}
	pod := new(big.Rat).Add(appValue, proxyValue)
	input := podSizeInput("appEphemeralStorage", "proxyEphemeralStorage", args.AppEphemeralStorage != nil, args.ProxyEphemeralStorage != nil)
	if pod.Cmp(autopilotPodMinEphemeralStorage) < 0 {
		return "", "", core.InputErrorf(input, "%s and %s must make at least %s together: below it Autopilot raises the app pod's ephemeral storage, and each container's logs count against its own",
			appNamed, proxyNamed, mebibytes(autopilotPodMinEphemeralStorage))
	}
	if pod.Cmp(autopilotPodMaxEphemeralStorage) > 0 {
		return "", "", core.InputErrorf(input, "%s and %s must make at most 10Gi together: Autopilot rejects an app pod with more ephemeral storage; a larger working set belongs in a generic ephemeral volume",
			appNamed, proxyNamed)
	}
	return app, proxy, nil
}

func appQuantity(input string, value *string, fallback, examples string) (string, *big.Rat, error) {
	resolved := fallback
	if value != nil {
		if *value == "" {
			return "", nil, core.InputErrorf(input, "%s is empty; leave it unset for %s", input, fallback)
		}
		resolved = *value
	}
	quantity, err := quantityValue(resolved)
	switch {
	case errors.Is(err, errQuantityExponent):
		return "", nil, core.InputErrorf(input, "%s %q has a decimal exponent outside e%d to e%d, the range of the suffixes n to E; write it with a suffix, such as %s", input, resolved, minQuantityExponent, maxQuantityExponent, examples)
	case err != nil:
		return "", nil, core.InputErrorf(input, "%s %q is not a Kubernetes quantity, such as %s", input, resolved, examples)
	case quantity.Sign() <= 0:
		return "", nil, core.InputErrorf(input, "%s %q must be more than 0, such as %s", input, resolved, examples)
	}
	return resolved, quantity, nil
}

var (
	quantityBinarySuffixes  = map[string]uint{"Ki": 10, "Mi": 20, "Gi": 30, "Ti": 40, "Pi": 50, "Ei": 60}
	quantityDecimalSuffixes = map[string]int{"n": -9, "u": -6, "m": -3, "": 0, "k": 3, "M": 6, "G": 9, "T": 12, "P": 15, "E": 18}

	errNotQuantity      = errors.New("not a Kubernetes quantity")
	errQuantityExponent = errors.New("decimal exponent out of range")
)

const (
	minQuantityExponent = -9
	maxQuantityExponent = 18
)

func quantityValue(value string) (*big.Rat, error) {
	match := quantityRule.FindStringSubmatch(value)
	if match == nil {
		return nil, errNotQuantity
	}
	number, ok := new(big.Rat).SetString(match[1])
	if !ok {
		return nil, errNotQuantity
	}
	suffix := match[2]
	if shift, ok := quantityBinarySuffixes[suffix]; ok {
		return number.Mul(number, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), shift))), nil
	}
	exponent, ok := quantityDecimalSuffixes[suffix]
	if !ok {
		var err error
		exponent, err = strconv.Atoi(suffix[1:])
		if err != nil || exponent < minQuantityExponent || exponent > maxQuantityExponent {
			return nil, errQuantityExponent
		}
	}
	power := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs(exponent))), nil)
	if exponent < 0 {
		return number.Quo(number, new(big.Rat).SetInt(power)), nil
	}
	return number.Mul(number, new(big.Rat).SetInt(power)), nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func milliCPU(cores *big.Rat) string {
	return new(big.Rat).Mul(cores, big.NewRat(1000, 1)).FloatString(0) + "m"
}

func mebibytes(bytes *big.Rat) string {
	return new(big.Rat).Quo(bytes, new(big.Rat).SetInt64(1<<20)).FloatString(0) + "Mi"
}

// NewDispatch registers a Dispatch component after resolving all plain inputs, requiring the
// providers its network, cluster, database, generated secrets, and Kubernetes resources use, and
// looking up the cluster existingCluster names, when it names one. The cluster is then that one,
// which the component registers nothing for, or else the component's own; and the Cloud SQL
// instance is the one existingDatabaseInstance names, for which the component registers no
// DatabaseInstance, Database or User, or else the component's own. The component registers its
// network by default. With adoptedNetwork it uses a caller-owned network and subnet while keeping
// its own cluster and Cloud SQL instance. With existingNetwork it uses the network that the
// externally managed cluster and database run on.
//
// An apply that creates or updates the app's Deployment, or with roles each entry's Deployment,
// waits for its rollout up to that Deployment's Create and Update timeouts:
// terminationGracePeriodSeconds, 300 seconds of cloud-sql-proxy startup, envoy-dispatch's startup
// bound (1,800 seconds, or 60 with migrateStep) and a 600-second margin, 2,735 seconds with the
// default grace period, 995 with migrateStep, and longer with a longer grace period. With
// migrateStep every app Deployment depends on the migrate Job, so the apply first waits for the
// Job, up to its own Create and Update timeouts, which equal its activeDeadlineSeconds
// (migrateDeadlineSeconds, 1,800 seconds by default), and the two waits add up: 2,795 seconds with
// the default grace period and deadline. With migrateStep and roles, the merge-window, front-door
// and listener Deployments depend on the Job too, so a Job that fails changes no Deployment of the
// component; without roles, those three do not wait for it. With replaceUnderHold true,
// heldReplacement gives each app Deployment pulumi.com/skipAwait: the timeouts stay registered,
// but the apply does not wait for its readiness. The margin covers scheduling, image pulls,
// readiness and any minReadySeconds, and in a roll above one replica the pods after the first,
// which run no migration; it does not grow with the replica count. With roles, the Deployment of
// the entry that runs api waits for each other entry's (newDispatchKubernetes), so its wait starts
// once theirs end, and an apply can wait two of these waits in turn, after the Job's. A consumer's
// job deadline must budget for those waits plus its Preview, its other work and the reserves it
// keeps after the apply. Nothing bounds the rest of an apply, so a job with a finite deadline can
// still stop Pulumi in the middle of another operation and leave the stack's lock held. A delete
// of the app's Deployment, and every other Deployment, keeps the provider's default timeout.
func NewDispatch(ctx *pulumi.Context, name string, args *DispatchArgs, opts ...pulumi.ResourceOption) (*Dispatch, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", dispatchType, core.SeedRefusal("the component's name"))
	}
	s, err := newDispatchSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", dispatchType, name, err)
	}
	if err := providers.Require(ctx.Context(), dispatchType, "gcp", opts...); err != nil {
		return nil, err
	}
	if !s.clusterOnly {
		if err := providers.Require(ctx.Context(), dispatchType, "random", opts...); err != nil {
			return nil, err
		}
	}
	if s.frontDoor {
		if err := providers.Require(ctx.Context(), dispatchType, "tailscale", opts...); err != nil {
			return nil, err
		}
	}
	gcpProvider, err := providerFor(ctx.Context(), "gcp", opts...)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", dispatchType, name, err)
	}
	newCluster := newDispatchCluster
	if s.existingCluster != nil {
		existing, err := lookupDispatchCluster(ctx, s, gcpProvider)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", dispatchType, name, err)
		}
		newCluster = func(_ *pulumi.Context, _ *Dispatch, name string, _ dispatchSettings, vpc *dispatchNetwork) (*dispatchCluster, error) {
			return newDispatchExistingCluster(name, vpc, existing), nil
		}
	}

	comp := &Dispatch{}
	if err := ctx.RegisterComponentResource(dispatchType, name, comp, opts...); err != nil {
		return nil, err
	}
	vpc, err := newDispatchNetwork(ctx, comp, s, gcpProvider)
	if err != nil {
		return nil, err
	}
	cloud, err := newCluster(ctx, comp, name, s, vpc)
	if err != nil {
		return nil, err
	}
	comp.ClusterName = cloud.name
	comp.Kubeconfig = cloud.kubeconfig
	comp.ServiceAccountIssuer = cloud.issuer
	if s.clusterOnly {
		empty := pulumi.String("").ToStringOutput()
		comp.Url, comp.DatabaseInstance, comp.Principal = empty, empty, empty
		comp.AgentToken, comp.ServiceAccountSubject, comp.ServiceAccountUid = empty, empty, empty
		comp.ListenerServiceAccountUid = empty
		return comp, nil
	}
	database, err := newDispatchDatabase(ctx, comp, name, args, s, vpc, cloud)
	if err != nil {
		return nil, err
	}
	uids, err := newDispatchKubernetes(ctx, comp, name, args, s, cloud, database)
	if err != nil {
		return nil, err
	}
	comp.DatabaseInstance = database.connectionName
	comp.Principal = database.principal
	comp.ServiceAccountUid = uids.app
	comp.ListenerServiceAccountUid = uids.listener
	comp.AgentToken = database.agentToken
	comp.Url = pulumi.String(s.serverURL()).ToStringOutput()
	comp.ServiceAccountSubject = pulumi.String(dispatchServiceAccountSubject(s)).ToStringOutput()
	return comp, nil
}
