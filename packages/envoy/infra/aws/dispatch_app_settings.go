package aws

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/oidc"
)

type dispatchAppSettings struct {
	core.DispatchAppSettings[string]
	OIDCAWSIssuer             string
	OIDCAWSAudience           string
	AccessAccounts            []string
	ProjectRepositoryReaders  []string
	PrivacyStores             []string
	GitHubLinkClientSecretARN string
	CancelAppPemSecretARN     string
	AzureEmbedKeySecretARN    string
}

func renderDispatchAppSettings(s dispatchAppSettings) (env, secrets []core.Object, err error) {
	if err := s.checkIdentity(); err != nil {
		return nil, nil, err
	}
	if err := s.checkIntegrations(); err != nil {
		return nil, nil, err
	}
	s.GitHubLink = s.GitHubLinkClientSecretARN != ""
	groups := s.Env(func(value string) string { return value })
	for _, group := range [][]core.DispatchAppEnvVar[string]{
		groups.MergeWindow, groups.Origins, groups.ParentStatus, groups.IssueRules, groups.NATS, groups.ServiceIdentity,
		groups.GitHubApp, groups.VerdictApp, groups.GitHubLink, groups.MergeGroupCancel,
		groups.AzureEmbedding, groups.AzureIdentity, groups.Profiling,
	} {
		for _, entry := range group {
			if bus.HoldsSeed(entry.Value) {
				return nil, nil, core.SeedRefusal(entry.Name)
			}
			env = append(env, environment(entry.Name, entry.Value))
		}
	}
	if s.OIDCAWSIssuer != "" {
		env = append(env, environment("DISPATCH_OIDC_AWS_ISSUER", s.OIDCAWSIssuer), environment("DISPATCH_OIDC_AWS_AUDIENCE", s.OIDCAWSAudience))
	}
	if len(s.AccessAccounts) > 0 {
		env = append(env, environment("DISPATCH_ACCESS_ACCOUNTS", dispatchCommaEntries(s.AccessAccounts)))
	}
	if len(s.ProjectRepositoryReaders) > 0 {
		env = append(env, environment("DISPATCH_PROJECT_REPOSITORY_READERS", strings.Join(s.ProjectRepositoryReaders, " ")))
	}
	if len(s.PrivacyStores) > 0 {
		env = append(env, environment("DISPATCH_PRIVACY_STORES", dispatchCommaEntries(s.PrivacyStores)))
	}
	for _, secret := range []struct{ input, setting, arn string }{
		{"githubLinkClientSecretArn", "DISPATCH_GITHUB_LINK_CLIENT_SECRET", s.GitHubLinkClientSecretARN},
		{"cancelAppPemSecretArn", "DISPATCH_CANCEL_APP_PEM_B64", s.CancelAppPemSecretARN},
		{"azureEmbedKeySecretArn", "DISPATCH_AZURE_EMBED_KEY", s.AzureEmbedKeySecretARN},
	} {
		if secret.arn == "" {
			continue
		}
		if !natsSeedSecretArnShape.MatchString(secret.arn) {
			return nil, nil, core.InputErrorf(secret.input, "%s must be a full Secrets Manager ARN", secret.input)
		}
		secrets = append(secrets, secretFrom(secret.setting, secret.arn))
	}
	return env, secrets, nil
}

func (s dispatchAppSettings) checkIdentity() error {
	for _, pair := range []struct{ issuer, audience, issuerInput, audienceInput string }{
		{s.OIDCIssuer, s.OIDCAudience, "oidcIssuer", "oidcAudience"},
		{s.OIDCAWSIssuer, s.OIDCAWSAudience, "oidcAwsIssuer", "oidcAwsAudience"},
	} {
		if bus.HoldsSeed(pair.issuer) || bus.HoldsSeed(pair.audience) {
			return core.InputErrorf(pair.issuerInput, "an OIDC issuer or audience may not contain a NATS seed")
		}
		issuer, audience := strings.TrimSpace(pair.issuer), strings.TrimSpace(pair.audience)
		switch {
		case issuer == "" && (pair.issuer != "" || audience != ""):
			return core.InputErrorf(pair.issuerInput, "%s is required with %s", pair.issuerInput, pair.audienceInput)
		case audience == "" && (pair.audience != "" || issuer != ""):
			return core.InputErrorf(pair.audienceInput, "%s is required with %s", pair.audienceInput, pair.issuerInput)
		}
	}
	issuers, err := oidc.ParseNamedIssuers("oidcIssuer", strings.TrimSpace(s.OIDCIssuer))
	if err != nil {
		return core.InputErrorf("oidcIssuer", "%v", err)
	}
	if s.OIDCAWSIssuer != "" {
		issuer := strings.TrimSpace(s.OIDCAWSIssuer)
		if err := awsoidc.IssuerRefusal("oidcAwsIssuer", issuer); err != nil {
			return core.InputErrorf("oidcAwsIssuer", "%v", err)
		}
		if slices.ContainsFunc(issuers, func(other oidc.NamedIssuer) bool { return other.URL == issuer }) {
			return core.InputErrorf("oidcAwsIssuer", "oidcAwsIssuer must differ from the issuers in oidcIssuer")
		}
	}
	return s.checkRouteLists(len(issuers) > 0, s.OIDCAWSIssuer != "")
}

func (s dispatchAppSettings) checkRouteLists(projected, awsConfigured bool) error {
	awsRole := false
	for _, list := range []struct {
		input   string
		entries []string
		stores  bool
	}{
		{"sessionMoveConsumers", s.SessionMoveConsumers, false},
		{"projectRepositoryReaders", s.ProjectRepositoryReaders, false},
		{"accessAccounts", s.AccessAccounts, false},
		{"privacyStores", s.PrivacyStores, true},
	} {
		for _, entry := range list.entries {
			if bus.HoldsSeed(entry) {
				return core.InputErrorf(list.input, "a route principal may not contain a NATS seed")
			}
			if entry == "" || strings.ContainsFunc(entry, unicode.IsSpace) {
				return core.InputErrorf(list.input, "each entry must name one service account or IAM role")
			}
			subject := entry
			if list.stores {
				store, principal, ok := strings.Cut(entry, "/")
				if !ok || store == "" || principal == "" {
					return core.InputErrorf(list.input, "each entry must name a store and its service account or IAM role as <store>/<principal>")
				}
				subject = principal
			}
			if strings.HasPrefix(subject, "arn:") {
				if !awsoidc.ValidRoleARN(subject) {
					return core.InputErrorf(list.input, "%s requires an exact IAM role ARN", list.input)
				}
				if !awsConfigured {
					return core.InputErrorf(list.input, "%s requires oidcAwsIssuer and oidcAwsAudience for IAM roles", list.input)
				}
				awsRole = true
			} else if !projected {
				return core.InputErrorf(list.input, "%s requires oidcIssuer and oidcAudience for projected service accounts", list.input)
			}
		}
	}
	if awsConfigured && !awsRole {
		return core.InputErrorf("oidcAwsIssuer", "oidcAwsIssuer requires at least one IAM role in a Dispatch route list")
	}
	return nil
}

func (s dispatchAppSettings) checkIntegrations() error {
	if len(s.MergeWindowRepos) > 0 && s.MergeWindowWorkerURL == "" {
		return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos requires a merge-window worker URL")
	}
	if s.AppID != "" && s.AppClientID == "" {
		return core.InputErrorf("githubAppId", "githubAppId requires githubAppClientId")
	}
	if s.GitHubLinkClientSecretARN != "" && (s.AppClientID == "" || s.ServerURL == "") {
		return core.InputErrorf("githubLinkClientSecretArn", "githubLinkClientSecretArn requires a GitHub App client ID and a public Dispatch server URL")
	}
	if len(s.MergeGroupCancels) > 0 || s.CancelAppClientID != "" || s.CancelAppID != "" || s.CancelAppPemSecretARN != "" {
		if s.CancelAppClientID == "" || s.CancelAppID == "" || s.CancelAppPemSecretARN == "" {
			return core.InputErrorf("mergeGroupCancels", "the merge-group cancel App requires cancelAppClientId, cancelAppId and cancelAppPemSecretArn")
		}
	}
	federated := s.AzureTenantID != "" || s.AzureClientID != "" || s.AzureFederatedTokenFile != ""
	if federated && (s.AzureTenantID == "" || s.AzureClientID == "" || s.AzureFederatedTokenFile == "") {
		return core.InputErrorf("azureFederatedTokenFile", "Azure federation requires azureTenantId, azureClientId and azureFederatedTokenFile")
	}
	if s.AzureEmbedEndpoint != "" {
		if s.AzureEmbedTokensPerMinute < 1 {
			return core.InputErrorf("azureEmbedTokensPerMinute", "azureEmbedTokensPerMinute must be positive with azureEmbedEndpoint")
		}
		if (s.AzureEmbedKeySecretARN != "") == federated {
			return core.InputErrorf("azureEmbedEndpoint", "Azure embedding requires exactly one credential, azureEmbedKeySecretArn or Azure federation")
		}
	} else if s.AzureEmbedDeployment != "" || s.AzureEmbedHedgeDeployment != "" || s.AzureEmbedKeepWarmDeployment != "" || s.AzureEmbedKeepWarmInterval != "" || s.AzureEmbedTokensPerMinute != 0 || s.AzureEmbedKeySecretARN != "" || federated {
		return core.InputErrorf("azureEmbedEndpoint", "azureEmbedEndpoint is required with Azure embedding settings")
	}
	if s.PprofPort < 0 || s.PprofPort > 65535 {
		return core.InputErrorf("pprofPort", "pprofPort must be a port number 1–65535 when set")
	}
	return core.CheckConsumerNames("consumerNames", s.ConsumerNames)
}

func dispatchCommaEntries(entries []string) string {
	if slices.ContainsFunc(entries, func(entry string) bool { return strings.Contains(entry, ",") }) {
		data, _ := json.Marshal(entries)
		return string(data)
	}
	return strings.Join(entries, ",")
}
