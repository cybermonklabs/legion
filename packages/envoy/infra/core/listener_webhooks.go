package core

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
)

// ListenerWebhooks holds the non-secret options for the listener's webhook handlers.
type ListenerWebhooks struct {
	Providers               []string
	MentionTrigger          *string
	ReviewerAppID           *string
	VerdictAppID            *string
	MergeWindowAppID        *string
	MergeBotAppID           *string
	BodyBudget              *int
	GitHubRepositoryRenames string
	CILane                  bool
	CIVerify                bool
	GitHubCICopies          bool
	GitHubBodies            bool
	GitHubRepositoryCache   bool
	GitHubMergeStateForm    bool
}

type listenerWebhookText struct {
	field, variable string
	value           *string
	appID           bool
}

func (c ListenerWebhooks) githubTexts() []listenerWebhookText {
	return []listenerWebhookText{
		{"mentionTrigger", "ENVOY_GITHUB_MENTION_TRIGGER", c.MentionTrigger, false},
		{"reviewerAppId", "ENVOY_REVIEWER_APP_ID", c.ReviewerAppID, false},
		{"verdictAppId", "ENVOY_VERDICT_APP_ID", c.VerdictAppID, true},
		{"mergeWindowAppId", "ENVOY_MERGE_WINDOW_APP_ID", c.MergeWindowAppID, true},
		{"mergeBotAppId", "ENVOY_MERGE_BOT_APP_ID", c.MergeBotAppID, true},
	}
}

type listenerWebhookSwitch struct {
	field, variable string
	enabled         bool
}

func (c ListenerWebhooks) githubSwitches() []listenerWebhookSwitch {
	return []listenerWebhookSwitch{
		{"ciLane", "ENVOY_CI_LANE", c.CILane},
		{"ciVerify", "ENVOY_CI_VERIFY", c.CIVerify},
		{"githubCICopies", "ENVOY_GITHUB_CI_COPIES", c.GitHubCICopies},
		{"githubBodies", "ENVOY_GITHUB_BODIES", c.GitHubBodies},
		{"githubRepositoryCache", "ENVOY_GITHUB_REPOSITORY_CACHE", c.GitHubRepositoryCache},
		{"githubMergeStateForm", "ENVOY_GITHUB_MERGE_STATE_FORM", c.GitHubMergeStateForm},
	}
}

func (c ListenerWebhooks) Check() error {
	for i, provider := range c.Providers {
		if bus.HoldsSeed(provider) {
			return InputErrorf("webhooks", "%w", SeedRefusal("webhooks"))
		}
		if provider != "github" && provider != "slack" {
			return InputErrorf("webhooks", "webhooks[%d] %q must be github or slack", i, provider)
		}
		if slices.Contains(c.Providers[:i], provider) {
			return InputErrorf("webhooks", "webhooks lists %q more than once", provider)
		}
	}
	github := slices.Contains(c.Providers, "github")
	for _, setting := range c.githubTexts() {
		if setting.value == nil {
			continue
		}
		if !github {
			return InputErrorf(setting.field, "%s is given for webhook \"github\", which webhooks does not list", setting.field)
		}
		if bus.HoldsSeed(*setting.value) {
			return InputErrorf(setting.field, "%w", SeedRefusal(setting.field))
		}
		value := strings.TrimSpace(*setting.value)
		if value == "" {
			return InputErrorf(setting.field, "%s is blank: give a value or leave it out", setting.field)
		}
		if strings.ContainsFunc(*setting.value, unicode.IsControl) {
			return InputErrorf(setting.field, "%s contains a control character", setting.field)
		}
		if setting.appID && !contracts.IsGithubAppID(value) {
			return InputErrorf(setting.field, "%s %q is not a GitHub App id: a whole number above 0, with no leading zero", setting.field, value)
		}
	}
	if github && c.VerdictAppID == nil && c.ReviewerAppID == nil {
		return InputErrorf("verdictAppId", "verdictAppId or the legacy reviewerAppId is required with webhook \"github\"")
	}
	for _, setting := range c.githubSwitches() {
		if setting.enabled && !github {
			return InputErrorf(setting.field, "%s requires webhook \"github\"", setting.field)
		}
	}
	if c.BodyBudget != nil && *c.BodyBudget < 1 {
		return InputErrorf("webhookBodyBudget", "webhookBodyBudget must be a positive number of bytes")
	}
	if bus.HoldsSeed(c.GitHubRepositoryRenames) {
		return InputErrorf("githubRepositoryRenames", "%w", SeedRefusal("githubRepositoryRenames"))
	}
	if strings.ContainsFunc(c.GitHubRepositoryRenames, unicode.IsControl) {
		return InputErrorf("githubRepositoryRenames", "githubRepositoryRenames contains a control character")
	}
	if _, err := ghrename.Parse(c.GitHubRepositoryRenames); err != nil {
		return InputErrorf("githubRepositoryRenames", "githubRepositoryRenames: %w", err)
	}
	return nil
}

func (c ListenerWebhooks) Env() ([]string, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	var env []string
	if len(c.Providers) > 0 {
		env = append(env, "ENVOY_WEBHOOKS="+strings.Join(c.Providers, ","))
	}
	for _, setting := range c.githubTexts() {
		if setting.value != nil {
			env = append(env, setting.variable+"="+*setting.value)
		}
	}
	for _, setting := range c.githubSwitches() {
		if setting.enabled {
			env = append(env, setting.variable+"=on")
		}
	}
	if c.BodyBudget != nil {
		env = append(env, "ENVOY_WEBHOOK_BODY_BUDGET="+strconv.Itoa(*c.BodyBudget))
	}
	if c.GitHubRepositoryRenames != "" {
		env = append(env, "ENVOY_GITHUB_REPOSITORY_RENAMES="+c.GitHubRepositoryRenames)
	}
	return env, nil
}
