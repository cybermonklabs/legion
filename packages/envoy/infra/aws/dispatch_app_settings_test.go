package aws

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestDispatchAppSettingsReachDispatchConfigCheck(t *testing.T) {
	t.Parallel()
	const azureKeyARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/azure-key-Ab12Cd"
	const linkSecretARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/github-link-Ab12Cd"
	const cancelKeyARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/cancel-key-Ab12Cd"
	settings := dispatchAppSettings{
		DispatchAppSettings: core.DispatchAppSettings[string]{
			IssueCreateScope:                   true,
			IssueCreateOutageProjects:          []string{"ACME", "OPS"},
			RequireOutsideTaskArchitectSession: true,
			ParentStatusRuleProjects:           []string{"ACME", "OPS"},
			ServedOrigins:                      []string{"https://alternate.example.com"},
			FormerOrigins:                      []string{"https://former.example.com"},
			TrustedProxyRanges:                 []string{"192.0.2.0/24", "2001:db8::/64"},
			ConversationFrameOrigins:           []string{"https://frames.example.net"},
			OIDCIssuer:                         "cluster=https://issuer.example.com",
			OIDCAudience:                       "dispatch",
			SessionMoveConsumers:               []string{"system:serviceaccount:example:mover=cluster"},
			AppClientID:                        "example-app",
			AppID:                              "1001",
			VerdictAppID:                       "1002",
			ServerURL:                          "https://dispatch.example.com",
			MergeGroupCancels:                  []string{"acme/widgets/ci.yml"},
			CancelAppClientID:                  "example-cancel",
			CancelAppID:                        "1003",
			AzureEmbedEndpoint:                 "https://embeddings.example.com/models",
			AzureEmbedDeployment:               "primary",
			AzureEmbedHedgeDeployment:          "hedge",
			AzureEmbedTokensPerMinute:          600,
			AzureEmbedKeepWarmInterval:         "45s",
			AzureEmbedKeepWarmDeployment:       "hedge",
			PprofPort:                          6060,
			NATSReplicas:                       3,
			StreamsOperatorMade:                true,
			ConsumerNames:                      "fresh",
		},
		AzureEmbedKeySecretARN:    azureKeyARN,
		GitHubLinkClientSecretARN: linkSecretARN,
		CancelAppPemSecretARN:     cancelKeyARN,
	}
	env, secrets, err := renderDispatchAppSettings(settings)
	require.NoError(t, err)
	values := dispatchAppTestValues(t, env, "value")
	for name, want := range map[string]string{
		"DISPATCH_ISSUE_CREATE_SCOPE":                     "on",
		"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS":           "ACME OPS",
		"DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION": "on",
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS":            "ACME,OPS",
		"DISPATCH_SERVED_ORIGINS":                         "https://alternate.example.com",
		"DISPATCH_FORMER_ORIGINS":                         "https://former.example.com",
		"DISPATCH_TRUSTED_PROXY_RANGES":                   "192.0.2.0/24,2001:db8::/64",
		"DISPATCH_CONVERSATION_FRAME_ORIGINS":             "https://frames.example.net",
		"DISPATCH_OIDC_ISSUER":                            "cluster=https://issuer.example.com",
		"DISPATCH_OIDC_AUDIENCE":                          "dispatch",
		"DISPATCH_SESSION_MOVE_CONSUMERS":                 "system:serviceaccount:example:mover=cluster",
		"DISPATCH_APP_CLIENT_ID":                          "example-app",
		"DISPATCH_APP_ID":                                 "1001",
		"DISPATCH_VERDICT_APP_ID":                         "1002",
		"DISPATCH_GITHUB_LINK_CALLBACK_URL":               "https://dispatch.example.com/auth/github/callback",
		"DISPATCH_MERGE_GROUP_CANCELS":                    "acme/widgets/ci.yml",
		"DISPATCH_CANCEL_APP_CLIENT_ID":                   "example-cancel",
		"DISPATCH_CANCEL_APP_ID":                          "1003",
		"DISPATCH_EMBEDDER":                               "azure",
		"DISPATCH_AZURE_EMBED_ENDPOINT":                   "https://embeddings.example.com/models",
		"DISPATCH_AZURE_EMBED_DEPLOYMENT":                 "primary",
		"DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT":           "hedge",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE":          "600",
		"DISPATCH_EMBED_KEEP_WARM_INTERVAL":               "45s",
		"DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT":             "hedge",
		"DISPATCH_PPROF_PORT":                             "6060",
		"ENVOY_NATS_REPLICAS":                             "3",
		"ENVOY_STREAMS_OPERATOR_MADE":                     "1",
		"ENVOY_CONSUMER_NAMES":                            "fresh",
	} {
		require.Equal(t, want, values[name], name)
	}
	wantSecrets := map[string]string{
		"DISPATCH_AZURE_EMBED_KEY":           azureKeyARN,
		"DISPATCH_GITHUB_LINK_CLIENT_SECRET": linkSecretARN,
		"DISPATCH_CANCEL_APP_PEM_B64":        cancelKeyARN,
	}
	for name := range wantSecrets {
		require.NotContains(t, values, name)
	}
	require.Equal(t, wantSecrets, dispatchAppTestValues(t, secrets, "valueFrom"))

	values["DISPATCH_AZURE_EMBED_KEY"] = "fixture-key"
	values["DISPATCH_GITHUB_LINK_CLIENT_SECRET"] = "fixture-client-secret"
	_, values["DISPATCH_APP_PEM_B64"] = githubtest.Key(t)
	_, values["DISPATCH_CANCEL_APP_PEM_B64"] = githubtest.Key(t)
	check := dispatchAppConfigChecker(t, values)
	values["DISPATCH_ISSUE_CREATE_SCOPE"] = "enabled"
	out, err := check()
	require.Error(t, err)
	require.Contains(t, out, "DISPATCH_ISSUE_CREATE_SCOPE: invalid\n")
	values["DISPATCH_ISSUE_CREATE_SCOPE"] = "on"
	out, err = check()
	require.NoError(t, err, "%s", out)
	require.Equal(t, "config check: OK\n", out)
}

func TestDispatchAppSettingsScopeAWSOIDCRolesToTheirOwnRoutes(t *testing.T) {
	t.Parallel()
	const accessRole = "arn:aws:iam::123456789012:role/workloads/access,reader"
	const moveRole = "arn:aws:iam::123456789012:role/workloads/session-mover"
	const reposRole = "arn:aws:iam::123456789012:role/workloads/project-repos"
	const privacyRole = "kv/arn:aws:iam::123456789012:role/workloads/privacy,store"
	settings := dispatchAppSettings{
		DispatchAppSettings:      core.DispatchAppSettings[string]{SessionMoveConsumers: []string{moveRole}},
		OIDCAWSIssuer:            "https://example-account.tokens.sts.amazonaws.com",
		OIDCAWSAudience:          "dispatch",
		AccessAccounts:           []string{accessRole},
		ProjectRepositoryReaders: []string{reposRole},
		PrivacyStores:            []string{privacyRole},
	}
	env, secrets, err := renderDispatchAppSettings(settings)
	require.NoError(t, err)
	require.Empty(t, secrets)
	values := dispatchAppTestValues(t, env, "value")
	require.Equal(t, map[string]string{
		"DISPATCH_OIDC_AWS_ISSUER":            "https://example-account.tokens.sts.amazonaws.com",
		"DISPATCH_OIDC_AWS_AUDIENCE":          "dispatch",
		"DISPATCH_ACCESS_ACCOUNTS":            `["arn:aws:iam::123456789012:role/workloads/access,reader"]`,
		"DISPATCH_SESSION_MOVE_CONSUMERS":     moveRole,
		"DISPATCH_PROJECT_REPOSITORY_READERS": reposRole,
		"DISPATCH_PRIVACY_STORES":             `["kv/arn:aws:iam::123456789012:role/workloads/privacy,store"]`,
	}, values)

	check := dispatchAppConfigChecker(t, values)
	values["DISPATCH_PROJECT_REPOSITORY_READERS"] = "arn:aws:iam::123456789012:role/workloads/*"
	out, err := check()
	require.Error(t, err)
	require.Contains(t, out, "DISPATCH_PROJECT_REPOSITORY_READERS: invalid\n")
	values["DISPATCH_PROJECT_REPOSITORY_READERS"] = reposRole
	out, err = check()
	require.NoError(t, err, "%s", out)
	require.Equal(t, "config check: OK\n", out)

	settings.OIDCAWSAudience = ""
	_, _, err = renderDispatchAppSettings(settings)
	require.ErrorContains(t, err, "oidcAwsAudience")
	settings.OIDCAWSAudience = "dispatch"
	settings.AccessAccounts, settings.SessionMoveConsumers, settings.ProjectRepositoryReaders, settings.PrivacyStores = nil, nil, nil, nil
	_, _, err = renderDispatchAppSettings(settings)
	require.ErrorContains(t, err, "IAM role")
	settings.ProjectRepositoryReaders = []string{"arn:aws:iam::123456789012:role/workloads/*"}
	_, _, err = renderDispatchAppSettings(settings)
	require.ErrorContains(t, err, "exact IAM role ARN")
}

func TestDispatchAppSettingsWithoutInputsLeaveServerDefaultsInEffect(t *testing.T) {
	t.Parallel()
	env, secrets, err := renderDispatchAppSettings(dispatchAppSettings{})
	require.NoError(t, err)
	require.Empty(t, env)
	require.Empty(t, secrets)
}

func TestDispatchAppSettingsExposeTheAzureSecretAsAResourceInput(t *testing.T) {
	t.Parallel()
	const azureKeyARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/azure-key-Ab12Cd"
	a := &DispatchApplicationArgs{
		AzureEmbedEndpoint:        pulumi.String("https://embedding.example.com/models").ToStringOutput(),
		AzureEmbedTokensPerMinute: pulumi.IntRef(600),
		AzureEmbedKeySecretArn:    pulumi.String(azureKeyARN).ToStringOutput(),
	}
	require.NoError(t, a.check())
	require.Contains(t, a.inputs(), "azureEmbedEndpoint")
	require.Contains(t, a.inputs(), "azureEmbedKeySecretArn")
	require.Len(t, a.secretInputs(), 1)
	require.Contains(t, a.secretInputs(), "azureEmbedKeySecretArn")
	a.AzureTenantId, a.AzureClientId = pulumi.String("tenant"), pulumi.String("client")
	require.ErrorContains(t, a.check(), "exactly one credential")
}

func TestDispatchAppSettingsRefuseStageModeWithoutAGroupSize(t *testing.T) {
	t.Parallel()
	settings := &DispatchApplicationArgs{
		MergeWindowRepos: []string{"acme/widgets"},
		MergeBotModes:    map[string]string{"acme/widgets": "stage"},
	}
	var refusal *core.InputError
	require.ErrorAs(t, settings.check(), &refusal)
	require.Equal(t, "mergeBotGroupSizes", refusal.Input)
	require.ErrorContains(t, refusal, "has no group size")
	settings.MergeBotGroupSizes = map[string]int{"acme/widgets": 8}
	require.NoError(t, settings.check())
}

func dispatchAppConfigChecker(t *testing.T, values map[string]string) func() (string, error) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", "..", "cmd", "dispatch")})
	home := t.TempDir()
	values["DISPATCH_SERVER_URL"] = "https://dispatch.example.com"
	values["DATABASE_URL"] = "postgres://dispatch:example@127.0.0.1/dispatch?sslmode=disable"
	values["NATS_URLS"] = "nats://example.com:4222"
	values["ENVOY_ALLOW_REMOTE_NATS"] = "1"
	values["HOME"], values["XDG_CONFIG_HOME"] = home, home
	return func() (string, error) {
		cmd := exec.CommandContext(t.Context(), binary, "config", "check")
		cmd.Dir = home
		cmd.Env = make([]string, 0, len(values))
		for name, value := range values {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		data, err := cmd.CombinedOutput()
		return string(data), err
	}
}

func dispatchAppTestValues(t *testing.T, entries []core.Object, valueKey string) map[string]string {
	t.Helper()
	values := make(map[string]string, len(entries))
	for _, e := range entries {
		require.Len(t, e, 2)
		require.Equal(t, "name", e[0].Key)
		require.Equal(t, valueKey, e[1].Key)
		name := e[0].Value.(string)
		require.NotContains(t, values, name)
		values[name] = e[1].Value.(string)
	}
	return values
}
