package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/redact"
)

var _ = declareSettingGroup(settingGroup{
	Order: 55,
	Settings: []setting{
		{Name: "DISPATCH_BROKER_URL", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and neither refused nor open, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode",
			Description: "Base URL of the secrets broker the merge bot takes its GitHub profiles from: an https URL, or http on a loopback host, since Dispatch sends its identity token there. Dispatch mints the identity token of its purpose account at IAM Credentials, trades it for a session the broker serves as `dispatch-writer`, and asks that session for each profile's grant (`internal/dispatch/brokertokens`). Set with `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` or not at all. While a repository is in stage, drain or land mode, the boot asks for each of the broker's profiles and reads each such repository through each, one repository at a time, logs `merge bot profile served` or `merge bot profile refused` for each repository and profile, and refuses to start when a profile a repository's mode needs failed for that repository, or no broker is set: stage needs `GITHUB_MERGE_BOT_STAGE` and its `_WORKFLOWS` profile, drain and land also `GITHUB_MERGE_BOT_LAND`, its `_WORKFLOWS` profile and `GITHUB_DISPATCH_CHECKS`. A user name, a password, an `@` after its host, a query, a fragment or a path is refused, naming the setting alone: Dispatch builds every broker request on it."},
		{Name: "DISPATCH_BROKER_PROXY_URL", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and neither refused nor open, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode",
			Description: "URL of the broker's airlock proxy, an absolute http(s) URL with no credential. Every GitHub call and git push of the merge bot goes through it with the grant's placeholder, which the proxy swaps for the token it holds; the conflict worker's pushes and fetches for the bot go through it too."},
		{Name: "DISPATCH_BROKER_CA_FILE", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and neither refused nor open, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode",
			Description: "File holding the PEM certificate of the airlock's authority, which the proxy's certificate for each GitHub host chains to, and the one root the merge bot's GitHub calls and pushes trust. Read at startup: a file that cannot be read or holds no certificate refuses startup, naming the setting and not the path."},
		{Name: "DISPATCH_TEST_BROKER_IAM_URL", Required: "no",
			Description: "Origin of a stand-in for Google's IAM Credentials, where a test process mints its purpose account's identity token for the broker in place of `https://iamcredentials.googleapis.com`, for an end-to-end test only and never a real deployment: an absolute http(s) URL with a host and no query or fragment. Read only beside `DISPATCH_BROKER_URL`. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

// brokerSettings are the merge bot's broker settings in the order a refusal names them.
var brokerSettings = []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}

// Every GitHub call and git push uses the airlock's authority, so a broker URL alone cannot
// configure a writer. Companion requirements wait until all settings have been judged: fixing
// a refused or open member may unset it, while an accepted writing mode still needs the broker.
func mergeBotBroker(env settingValues, testHooksEnabled bool, writes func(accepted func(string) bool) bool, problems *settingProblems) brokertokens.Config {
	values := make([]string, len(brokerSettings))
	for i, name := range brokerSettings {
		values[i] = strings.TrimSpace(env.get(name))
	}
	var brokerURL, proxy string
	refusals := make([]error, len(brokerSettings))
	if values[0] != "" {
		brokerURL, refusals[0] = brokerURLSetting(values[0])
	}
	if values[1] != "" {
		proxy, refusals[1] = httpURLSetting("DISPATCH_BROKER_PROXY_URL", "the airlock proxy's URL", values[1])
	}
	if values[2] != "" {
		refusals[2] = brokerCAFileRefusal(values[2])
	}
	members := make([]togetherMember, len(brokerSettings))
	for i, name := range brokerSettings {
		problems.invalid(name, refusals[i])
		members[i] = member(name, values[i] != "")
	}
	needed := false
	broker := problems.setTogether(members, func(accepted func(string) bool) bool {
		needed = writes(accepted)
		return needed
	}, func(unset []string) error {
		if needed {
			return fmt.Errorf("a merge bot in stage, drain or land mode writes to GitHub with the secrets broker's profiles: set %s", strings.Join(unset, ", "))
		}
		return fmt.Errorf("DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are set together or not at all: %s %s unset",
			strings.Join(unset, " and "), pluralIs(len(unset)))
	})
	cfg := brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxy, CAFile: values[2]}
	iamErr := testHookURL(env, "DISPATCH_TEST_BROKER_IAM_URL", testHooksEnabled, &cfg.IAMCredentialsURL)
	problems.invalid("DISPATCH_TEST_BROKER_IAM_URL", iamErr)
	if strings.TrimSpace(env.get("DISPATCH_TEST_BROKER_IAM_URL")) != "" {
		var missingBroker error
		if values[0] == "" {
			missingBroker = errors.New("DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL")
		}
		problems.beside("DISPATCH_TEST_BROKER_IAM_URL", "invalid", missingBroker, "DISPATCH_BROKER_URL")
	}
	if !broker.whole || iamErr != nil {
		return brokertokens.Config{}
	}
	return cfg
}

// brokerURLSetting is DISPATCH_BROKER_URL's value as the broker session takes it, or why it is
// refused.
func brokerURLSetting(raw string) (string, error) {
	broker, err := httpURLSetting("DISPATCH_BROKER_URL", "the secrets broker's URL", raw)
	if err != nil {
		return "", err
	}
	if !cipherclient.TrustedBrokerURL(broker) {
		return "", errors.New("DISPATCH_BROKER_URL must be an https URL, or http on a loopback host: Dispatch sends its identity token there")
	}
	// The session builds every broker route, and the audience its identity token is minted for, on
	// this URL, so a path would break every request.
	if parsed, err := url.Parse(broker); err != nil || parsed.Path != "" {
		return "", fmt.Errorf("DISPATCH_BROKER_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(broker))
	}
	return broker, nil
}

// brokerCAFileRefusal is why DISPATCH_BROKER_CA_FILE's file is refused, or nil, naming no path.
func brokerCAFileRefusal(path string) error {
	if _, _, err := brokertokens.ReadCertificates(path); err != nil {
		if errors.Is(err, brokertokens.ErrNoCertificate) {
			return errors.New("DISPATCH_BROKER_CA_FILE holds no PEM certificate")
		}
		return errors.New("DISPATCH_BROKER_CA_FILE cannot be read")
	}
	return nil
}

func pluralIs(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}
