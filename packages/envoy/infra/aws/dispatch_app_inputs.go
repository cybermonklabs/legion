package aws

import (
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const dispatchAzureFederatedTokenFile = "/var/run/secrets/azure-federation/token"

// DispatchApplicationArgs configures optional Dispatch application features.
type DispatchApplicationArgs struct {
	MergeWindowRepos               []string          `pulumi:"mergeWindowRepos,optional"`
	MergeWindowQueueCaps           map[string]int    `pulumi:"mergeWindowQueueCaps,optional"`
	MergeWindowRunningHolderLimits map[string]string `pulumi:"mergeWindowRunningHolderLimits,optional"`
	MergeBotModes                  map[string]string `pulumi:"mergeBotModes,optional"`
	MergeBotGroupSizes             map[string]int    `pulumi:"mergeBotGroupSizes,optional"`
	MergeBotStacks                 []string          `pulumi:"mergeBotStacks,optional"`
	MergeWindowCIGateRepos         []string          `pulumi:"mergeWindowCIGateRepos,optional"`

	IssueCreateScope                   bool     `pulumi:"issueCreateScope,optional"`
	IssueCreateOutageProjects          []string `pulumi:"issueCreateOutageProjects,optional"`
	RequireOutsideTaskArchitectSession bool     `pulumi:"requireOutsideTaskArchitectSession,optional"`
	ParentStatusRuleProjects           []string `pulumi:"parentStatusRuleProjects,optional"`
	ServedOrigins                      []string `pulumi:"servedOrigins,optional"`
	FormerOrigins                      []string `pulumi:"formerOrigins,optional"`
	ConversationFrameOrigins           []string `pulumi:"conversationFrameOrigins,optional"`

	OidcIssuer               pulumi.StringInput `pulumi:"oidcIssuer,optional"`
	OidcAudience             string             `pulumi:"oidcAudience,optional"`
	OidcAwsIssuer            pulumi.StringInput `pulumi:"oidcAwsIssuer,optional"`
	OidcAwsAudience          string             `pulumi:"oidcAwsAudience,optional"`
	SessionMoveConsumers     []string           `pulumi:"sessionMoveConsumers,optional"`
	AccessAccounts           []string           `pulumi:"accessAccounts,optional"`
	ProjectRepositoryReaders []string           `pulumi:"projectRepositoryReaders,optional"`
	PrivacyStores            []string           `pulumi:"privacyStores,optional"`

	GithubAppId               string             `pulumi:"githubAppId,optional"`
	VerdictAppId              string             `pulumi:"verdictAppId,optional"`
	GithubLinkClientSecretArn pulumi.StringInput `pulumi:"githubLinkClientSecretArn,optional" provider:"secret"`
	MergeGroupCancels         []string           `pulumi:"mergeGroupCancels,optional"`
	CancelAppClientId         string             `pulumi:"cancelAppClientId,optional"`
	CancelAppId               string             `pulumi:"cancelAppId,optional"`
	CancelAppPemSecretArn     pulumi.StringInput `pulumi:"cancelAppPemSecretArn,optional" provider:"secret"`

	AzureEmbedEndpoint           pulumi.StringInput `pulumi:"azureEmbedEndpoint,optional"`
	AzureEmbedDeployment         pulumi.StringInput `pulumi:"azureEmbedDeployment,optional"`
	AzureEmbedHedgeDeployment    pulumi.StringInput `pulumi:"azureEmbedHedgeDeployment,optional"`
	AzureEmbedKeepWarmDeployment pulumi.StringInput `pulumi:"azureEmbedKeepWarmDeployment,optional"`
	AzureEmbedKeepWarmInterval   string             `pulumi:"azureEmbedKeepWarmInterval,optional"`
	AzureEmbedTokensPerMinute    *int               `pulumi:"azureEmbedTokensPerMinute,optional"`
	AzureEmbedKeySecretArn       pulumi.StringInput `pulumi:"azureEmbedKeySecretArn,optional" provider:"secret"`
	AzureTenantId                pulumi.StringInput `pulumi:"azureTenantId,optional"`
	AzureClientId                pulumi.StringInput `pulumi:"azureClientId,optional"`

	PprofPort           *int   `pulumi:"pprofPort,optional"`
	NatsReplicas        *int   `pulumi:"natsReplicas,optional"`
	StreamsOperatorMade bool   `pulumi:"streamsOperatorMade,optional"`
	ConsumerNames       string `pulumi:"consumerNames,optional"`
}

// Annotate assigns the Pulumi input object's schema token.
func (*DispatchApplicationArgs) Annotate(a infer.Annotator) {
	a.SetToken("aws", "DispatchApplication")
}

func (a *DispatchApplicationArgs) inputs() pulumi.StringMap {
	values := a.secretInputs()
	if a == nil {
		return values
	}
	for name, input := range map[string]pulumi.StringInput{
		"oidcIssuer":                   a.OidcIssuer,
		"oidcAwsIssuer":                a.OidcAwsIssuer,
		"azureEmbedEndpoint":           a.AzureEmbedEndpoint,
		"azureEmbedDeployment":         a.AzureEmbedDeployment,
		"azureEmbedHedgeDeployment":    a.AzureEmbedHedgeDeployment,
		"azureEmbedKeepWarmDeployment": a.AzureEmbedKeepWarmDeployment,
		"azureTenantId":                a.AzureTenantId,
		"azureClientId":                a.AzureClientId,
	} {
		if input == nil {
			continue
		}
		values[name] = input.ToStringOutput().ApplyT(func(value string) (string, error) {
			if bus.HoldsSeed(value) {
				return "", core.InputErrorf(name, "%w", core.SeedRefusal(name))
			}
			if strings.TrimSpace(value) == "" {
				return "", core.InputErrorf(name, "%s is blank; omit the input to use the default", name)
			}
			return value, nil
		}).(pulumi.StringOutput)
	}
	return values
}

func (a *DispatchApplicationArgs) secretInputs() pulumi.StringMap {
	values := pulumi.StringMap{}
	if a == nil {
		return values
	}
	for name, input := range map[string]pulumi.StringInput{
		"githubLinkClientSecretArn": a.GithubLinkClientSecretArn,
		"cancelAppPemSecretArn":     a.CancelAppPemSecretArn,
		"azureEmbedKeySecretArn":    a.AzureEmbedKeySecretArn,
	} {
		if input != nil {
			values[name] = dispatchSecretARN(name, input)
		}
	}
	return values
}

func (a *DispatchApplicationArgs) check() error {
	if a == nil {
		return nil
	}
	for _, entry := range []struct {
		issuerSet     bool
		audience      string
		issuer, field string
	}{
		{a.OidcIssuer != nil, a.OidcAudience, "oidcIssuer", "oidcAudience"},
		{a.OidcAwsIssuer != nil, a.OidcAwsAudience, "oidcAwsIssuer", "oidcAwsAudience"},
	} {
		if entry.issuerSet && strings.TrimSpace(entry.audience) == "" {
			return core.InputErrorf(entry.field, "%s is required with %s", entry.field, entry.issuer)
		}
		if !entry.issuerSet && entry.audience != "" {
			return core.InputErrorf(entry.issuer, "%s is required with %s", entry.issuer, entry.field)
		}
	}
	if (a.AzureTenantId == nil) != (a.AzureClientId == nil) {
		return core.InputErrorf("azureTenantId", "azureTenantId and azureClientId must be configured together")
	}
	if a.AzureEmbedEndpoint != nil {
		if a.AzureEmbedTokensPerMinute == nil || *a.AzureEmbedTokensPerMinute < 1 {
			return core.InputErrorf("azureEmbedTokensPerMinute", "azureEmbedTokensPerMinute must be positive with azureEmbedEndpoint")
		}
		if (a.AzureEmbedKeySecretArn != nil) == (a.AzureTenantId != nil) {
			return core.InputErrorf("azureEmbedEndpoint", "Azure embedding requires exactly one credential, azureEmbedKeySecretArn or Azure federation")
		}
	} else if a.AzureEmbedDeployment != nil || a.AzureEmbedHedgeDeployment != nil || a.AzureEmbedKeepWarmDeployment != nil || a.AzureEmbedKeepWarmInterval != "" || a.AzureEmbedTokensPerMinute != nil || a.AzureEmbedKeySecretArn != nil || a.AzureTenantId != nil {
		return core.InputErrorf("azureEmbedEndpoint", "azureEmbedEndpoint is required with Azure embedding settings")
	}
	if a.PprofPort != nil && (*a.PprofPort < 1 || *a.PprofPort > 65535) {
		return core.InputErrorf("pprofPort", "pprofPort must be a port number 1–65535 when set")
	}
	if a.NatsReplicas != nil {
		if _, err := bus.ParseNATSReplicas(strconv.Itoa(*a.NatsReplicas)); err != nil {
			return core.InputErrorf("natsReplicas", "%w", err)
		}
	}
	if err := a.checkMergeWindow(); err != nil {
		return err
	}
	s := a.renderSettings(nil)
	if err := s.checkRouteLists(a.OidcIssuer != nil, a.OidcAwsIssuer != nil); err != nil {
		return err
	}
	return core.CheckConsumerNames("consumerNames", a.ConsumerNames)
}

func (a *DispatchApplicationArgs) checkMergeWindow() error {
	repos := make([]string, 0, len(a.MergeWindowRepos))
	for i, repo := range a.MergeWindowRepos {
		name := strings.ToLower(strings.TrimSpace(repo))
		if bus.HoldsSeed(repo) || conflicts.CheckRepo(name) != nil {
			return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos[%d] must be a GitHub owner/repository name", i)
		}
		repos = append(repos, name)
	}
	env := map[string]string{}
	for _, setting := range a.renderSettings(nil).Env(func(v string) string { return v }).MergeWindow {
		if bus.HoldsSeed(setting.Value) {
			return core.SeedRefusal(setting.Name)
		}
		env[setting.Name] = setting.Value
	}
	if _, err := mergewindow.ParseQueueCaps(env["DISPATCH_MERGE_WINDOW_QUEUE_CAPS"], repos); err != nil {
		return core.InputErrorf("mergeWindowQueueCaps", "%w", err)
	}
	if _, err := mergewindow.ParseRunningHolderLimits(env["DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS"], repos); err != nil {
		return core.InputErrorf("mergeWindowRunningHolderLimits", "%w", err)
	}
	modes, err := mergebot.ParseModes(env["DISPATCH_MERGE_BOT_MODES"], repos)
	if err != nil {
		return core.InputErrorf("mergeBotModes", "%w", err)
	}
	if _, err := mergebot.ParseGroupSizes(env["DISPATCH_MERGE_BOT_GROUP_SIZES"], repos, modes); err != nil {
		return core.InputErrorf("mergeBotGroupSizes", "%w", err)
	}
	if _, err := mergebot.ParseStacks(env["DISPATCH_MERGE_BOT_STACKS"], repos); err != nil {
		return core.InputErrorf("mergeBotStacks", "%w", err)
	}
	if _, err := mergewindow.ParseCIGate(env["DISPATCH_MERGE_WINDOW_CI_GATE"], repos); err != nil {
		return core.InputErrorf("mergeWindowCIGateRepos", "%w", err)
	}
	return nil
}

func (a *DispatchApplicationArgs) renderSettings(v map[string]string) dispatchAppSettings {
	if a == nil {
		return dispatchAppSettings{}
	}
	s := dispatchAppSettings{
		DispatchAppSettings: core.DispatchAppSettings[string]{
			MergeWindowRepos:                   a.MergeWindowRepos,
			MergeWindowQueueCaps:               a.MergeWindowQueueCaps,
			MergeWindowRunningHolderLimits:     a.MergeWindowRunningHolderLimits,
			MergeBotModes:                      a.MergeBotModes,
			MergeBotGroupSizes:                 a.MergeBotGroupSizes,
			MergeBotStacks:                     a.MergeBotStacks,
			MergeWindowCIGateRepos:             a.MergeWindowCIGateRepos,
			IssueCreateScope:                   a.IssueCreateScope,
			IssueCreateOutageProjects:          a.IssueCreateOutageProjects,
			RequireOutsideTaskArchitectSession: a.RequireOutsideTaskArchitectSession,
			ParentStatusRuleProjects:           a.ParentStatusRuleProjects,
			ServedOrigins:                      a.ServedOrigins,
			FormerOrigins:                      a.FormerOrigins,
			ConversationFrameOrigins:           a.ConversationFrameOrigins,
			OIDCIssuer:                         v["oidcIssuer"],
			OIDCAudience:                       a.OidcAudience,
			SessionMoveConsumers:               a.SessionMoveConsumers,
			AppID:                              a.GithubAppId,
			VerdictAppID:                       a.VerdictAppId,
			MergeGroupCancels:                  a.MergeGroupCancels,
			CancelAppClientID:                  a.CancelAppClientId,
			CancelAppID:                        a.CancelAppId,
			AzureEmbedEndpoint:                 v["azureEmbedEndpoint"],
			AzureEmbedDeployment:               v["azureEmbedDeployment"],
			AzureEmbedHedgeDeployment:          v["azureEmbedHedgeDeployment"],
			AzureEmbedKeepWarmDeployment:       v["azureEmbedKeepWarmDeployment"],
			AzureEmbedKeepWarmInterval:         a.AzureEmbedKeepWarmInterval,
			AzureTenantID:                      v["azureTenantId"],
			AzureClientID:                      v["azureClientId"],
			StreamsOperatorMade:                a.StreamsOperatorMade,
			ConsumerNames:                      a.ConsumerNames,
		},
		OIDCAWSIssuer:             v["oidcAwsIssuer"],
		OIDCAWSAudience:           a.OidcAwsAudience,
		AccessAccounts:            a.AccessAccounts,
		ProjectRepositoryReaders:  a.ProjectRepositoryReaders,
		PrivacyStores:             a.PrivacyStores,
		GitHubLinkClientSecretARN: v["githubLinkClientSecretArn"],
		CancelAppPemSecretARN:     v["cancelAppPemSecretArn"],
		AzureEmbedKeySecretARN:    v["azureEmbedKeySecretArn"],
	}
	if a.AzureTenantId != nil && a.AzureClientId != nil {
		s.AzureFederatedTokenFile = dispatchAzureFederatedTokenFile
	}
	if a.AzureEmbedTokensPerMinute != nil {
		s.AzureEmbedTokensPerMinute = *a.AzureEmbedTokensPerMinute
	}
	if a.PprofPort != nil {
		s.PprofPort = *a.PprofPort
	}
	if a.NatsReplicas != nil {
		s.NATSReplicas = *a.NatsReplicas
	}
	return s
}

func (b *dispatchBuild) appSettings(v map[string]string) (env, secrets []core.Object, err error) {
	s := b.args.AppSettings.renderSettings(v)
	s.ServerURL = b.s.publicURL
	s.MergeWindowWorkerURL = v["mergeWindowUrl"]
	if b.args.GithubAppPemSecretArn != nil {
		s.AppClientID = b.args.GithubAppClientId
	}
	if b.args.Listener != nil {
		s.TrustedProxyRanges = b.args.Listener.TrustedProxyRanges
	}
	return renderDispatchAppSettings(s)
}
