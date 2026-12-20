package config

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// The settings of the broker's GitHub event reader (Config.GitHubEvents documents each).
const (
	cipherNATSTokenFileSetting = "BROKER_CIPHER_NATS_TOKEN_FILE"
	gitHubFreshLimitSetting    = "BROKER_GITHUB_FRESH_LIMIT"
)

// MaxGitHubFreshLimit is the most BROKER_GITHUB_FRESH_LIMIT may be: twice the 99.9th percentile of
// the events' measured lag, rounded up to a minute, is held to 2 to 10 minutes, so no answer the
// events keep fresh is older than this.
const MaxGitHubFreshLimit = 10 * time.Minute

// GitHubEvents is the broker's GitHub event reader's settings: Config.GitHubEvents documents each.
type GitHubEvents struct {
	TokenFile  string
	FreshLimit time.Duration
}

// loadGitHubEvents reads the reader's settings, beside the NATS auth service's, whose hub the
// reader dials: BROKER_CIPHER_NATS_TOKEN_FILE, its surrounding space trimmed, which needs
// BROKER_NATS_URLS and is refused without them, naming both and never the path; and
// BROKER_GITHUB_FRESH_LIMIT, a Go duration from 0 to MaxGitHubFreshLimit, 0 when unset or blank,
// refused otherwise, naming the setting.
func loadGitHubEvents(getenv func(string) string, hub NATSCallout) (GitHubEvents, error) {
	settings := GitHubEvents{TokenFile: strings.TrimSpace(getenv(cipherNATSTokenFileSetting))}
	if raw := strings.TrimSpace(getenv(gitHubFreshLimitSetting)); raw != "" {
		limit, err := time.ParseDuration(raw)
		if err != nil || limit < 0 || limit > MaxGitHubFreshLimit {
			return GitHubEvents{}, fmt.Errorf("%s must be a Go duration between 0 and %s, such as 4m, got %q", gitHubFreshLimitSetting, MaxGitHubFreshLimit, raw)
		}
		settings.FreshLimit = limit
	}
	if settings.TokenFile != "" && !hub.Enabled() {
		return GitHubEvents{}, errors.New(cipherNATSTokenFileSetting + " needs BROKER_NATS_URLS: the broker's own NATS client dials the hub the NATS auth service answers")
	}
	return settings, nil
}
