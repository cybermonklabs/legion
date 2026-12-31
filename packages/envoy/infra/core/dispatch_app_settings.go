package core

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

// DispatchAppSettings holds shared Dispatch settings. T carries values that may
// come from other resources, such as a cluster issuer or a worker address.
type DispatchAppSettings[T comparable] struct {
	MergeWindowWorkerURL           T
	MergeWindowRepos               []string
	MergeWindowQueueCaps           map[string]int
	MergeWindowRunningHolderLimits map[string]string
	MergeBotModes                  map[string]string
	MergeBotGroupSizes             map[string]int
	MergeBotStacks                 []string
	MergeWindowCIGateRepos         []string

	ServedOrigins                      []string
	FormerOrigins                      []string
	TrustedProxyRanges                 []string
	ConversationFrameOrigins           []string
	ParentStatusRuleProjects           []string
	IssueCreateScope                   bool
	RequireOutsideTaskArchitectSession bool
	IssueCreateOutageProjects          []string

	NATSReplicas        int
	StreamsOperatorMade bool
	ConsumerNames       string

	OIDCIssuer           T
	OIDCAudience         string
	SessionMoveConsumers []string

	AppClientID       string
	AppID             string
	VerdictAppID      string
	GitHubLink        bool
	ServerURL         string
	MergeGroupCancels []string
	CancelAppClientID string
	CancelAppID       string

	AzureEmbedEndpoint           T
	AzureEmbedDeployment         T
	AzureEmbedHedgeDeployment    T
	AzureEmbedKeepWarmDeployment T
	AzureEmbedKeepWarmInterval   string
	AzureEmbedTokensPerMinute    int
	AzureTenantID                T
	AzureClientID                T
	AzureFederatedTokenFile      string

	PprofPort int
}

// DispatchAppEnvVar is an environment entry for a Dispatch process.
type DispatchAppEnvVar[T any] struct {
	Name  string
	Value T
}

// DispatchAppEnvGroups lets components keep environment ordering when they
// insert platform-specific settings and credentials between these entries.
type DispatchAppEnvGroups[T any] struct {
	MergeWindow, Origins, ParentStatus, IssueRules, NATS, ServiceIdentity []DispatchAppEnvVar[T]
	GitHubApp, VerdictApp, GitHubLink, MergeGroupCancel                   []DispatchAppEnvVar[T]
	AzureEmbedding, AzureIdentity, Profiling                              []DispatchAppEnvVar[T]
}

// Env renders the shared application environment without selecting credentials
// or resolving output values. literal lifts a plain string into T.
func (s DispatchAppSettings[T]) Env(literal func(string) T) DispatchAppEnvGroups[T] {
	var groups DispatchAppEnvGroups[T]
	var unset T
	put := func(group *[]DispatchAppEnvVar[T], name string, value T) {
		if value != unset {
			*group = append(*group, DispatchAppEnvVar[T]{name, value})
		}
	}
	text := func(group *[]DispatchAppEnvVar[T], name, value string) {
		if value != "" {
			put(group, name, literal(value))
		}
	}

	put(&groups.MergeWindow, "DISPATCH_MERGE_WINDOW_WORKER_URL", s.MergeWindowWorkerURL)
	text(&groups.MergeWindow, "DISPATCH_MERGE_WINDOW_REPOS", strings.Join(s.MergeWindowRepos, ","))
	text(&groups.MergeWindow, "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", dispatchRepoMap(s.MergeWindowQueueCaps, strconv.Itoa))
	text(&groups.MergeWindow, "DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", dispatchRepoMap(s.MergeWindowRunningHolderLimits, strings.TrimSpace))
	text(&groups.MergeWindow, "DISPATCH_MERGE_BOT_MODES", dispatchRepoMap(s.MergeBotModes, func(mode string) string { return mode }))
	text(&groups.MergeWindow, "DISPATCH_MERGE_BOT_GROUP_SIZES", dispatchRepoMap(s.MergeBotGroupSizes, strconv.Itoa))
	text(&groups.MergeWindow, "DISPATCH_MERGE_BOT_STACKS", strings.Join(slices.Sorted(slices.Values(s.MergeBotStacks)), ","))
	text(&groups.MergeWindow, "DISPATCH_MERGE_WINDOW_CI_GATE", strings.Join(slices.Sorted(slices.Values(s.MergeWindowCIGateRepos)), ","))

	text(&groups.Origins, "DISPATCH_SERVED_ORIGINS", strings.Join(s.ServedOrigins, ","))
	text(&groups.Origins, "DISPATCH_FORMER_ORIGINS", strings.Join(s.FormerOrigins, ","))
	text(&groups.Origins, "DISPATCH_TRUSTED_PROXY_RANGES", strings.Join(s.TrustedProxyRanges, ","))
	text(&groups.Origins, "DISPATCH_CONVERSATION_FRAME_ORIGINS", strings.Join(s.ConversationFrameOrigins, ","))
	text(&groups.ParentStatus, "DISPATCH_PARENT_STATUS_RULE_PROJECTS", strings.Join(s.ParentStatusRuleProjects, ","))
	if s.IssueCreateScope {
		text(&groups.IssueRules, "DISPATCH_ISSUE_CREATE_SCOPE", "on")
	}
	if s.RequireOutsideTaskArchitectSession {
		text(&groups.IssueRules, "DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION", "on")
	}
	text(&groups.IssueRules, "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", strings.Join(s.IssueCreateOutageProjects, " "))

	if s.NATSReplicas > 0 {
		text(&groups.NATS, "ENVOY_NATS_REPLICAS", strconv.Itoa(s.NATSReplicas))
	}
	if s.StreamsOperatorMade {
		text(&groups.NATS, bus.StreamsOperatorMadeEnvVar, "1")
	}
	text(&groups.NATS, EnvConsumerNames, s.ConsumerNames)

	if s.OIDCAudience != "" {
		put(&groups.ServiceIdentity, "DISPATCH_OIDC_ISSUER", s.OIDCIssuer)
		text(&groups.ServiceIdentity, "DISPATCH_OIDC_AUDIENCE", s.OIDCAudience)
	}
	text(&groups.ServiceIdentity, "DISPATCH_SESSION_MOVE_CONSUMERS", strings.Join(s.SessionMoveConsumers, " "))

	if s.AppClientID != "" {
		text(&groups.GitHubApp, "DISPATCH_APP_CLIENT_ID", s.AppClientID)
		text(&groups.GitHubApp, "DISPATCH_APP_ID", s.AppID)
	}
	text(&groups.VerdictApp, "DISPATCH_VERDICT_APP_ID", s.VerdictAppID)
	if s.GitHubLink {
		text(&groups.GitHubLink, "DISPATCH_GITHUB_LINK_CALLBACK_URL", s.ServerURL+"/auth/github/callback")
	}
	if s.CancelAppClientID != "" {
		text(&groups.MergeGroupCancel, "DISPATCH_MERGE_GROUP_CANCELS", strings.Join(s.MergeGroupCancels, ","))
		text(&groups.MergeGroupCancel, "DISPATCH_CANCEL_APP_CLIENT_ID", s.CancelAppClientID)
		text(&groups.MergeGroupCancel, "DISPATCH_CANCEL_APP_ID", s.CancelAppID)
	}

	if s.AzureEmbedEndpoint != unset {
		text(&groups.AzureEmbedding, "DISPATCH_EMBEDDER", "azure")
		put(&groups.AzureEmbedding, "DISPATCH_AZURE_EMBED_ENDPOINT", s.AzureEmbedEndpoint)
		text(&groups.AzureEmbedding, "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", strconv.Itoa(s.AzureEmbedTokensPerMinute))
		put(&groups.AzureEmbedding, "DISPATCH_AZURE_EMBED_DEPLOYMENT", s.AzureEmbedDeployment)
		put(&groups.AzureEmbedding, "DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT", s.AzureEmbedHedgeDeployment)
		text(&groups.AzureEmbedding, "DISPATCH_EMBED_KEEP_WARM_INTERVAL", s.AzureEmbedKeepWarmInterval)
		put(&groups.AzureEmbedding, "DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT", s.AzureEmbedKeepWarmDeployment)
	}
	if s.AzureFederatedTokenFile != "" {
		put(&groups.AzureIdentity, "DISPATCH_AZURE_TENANT_ID", s.AzureTenantID)
		put(&groups.AzureIdentity, "DISPATCH_AZURE_CLIENT_ID", s.AzureClientID)
		text(&groups.AzureIdentity, "DISPATCH_AZURE_FEDERATED_TOKEN_FILE", s.AzureFederatedTokenFile)
	}
	if s.PprofPort != 0 {
		text(&groups.Profiling, "DISPATCH_PPROF_PORT", strconv.Itoa(s.PprofPort))
	}
	return groups
}

func dispatchRepoMap[T any](m map[string]T, format func(T) string) string {
	entries := make([]string, 0, len(m))
	for _, repo := range slices.Sorted(maps.Keys(m)) {
		entries = append(entries, repo+"="+format(m[repo]))
	}
	return strings.Join(entries, ",")
}
