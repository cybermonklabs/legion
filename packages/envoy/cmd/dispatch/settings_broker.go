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
		{Name: "DISPATCH_BROKER_URL", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and not refused or open other than through a refused setting of the same group, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_WINDOW_CI_GATE` gate a repository",
			Description: "Base URL of the secrets broker the merge bot takes its GitHub profiles from: an https URL, or http on a loopback host, since Dispatch sends its identity token there. Dispatch mints the identity token of its purpose account at IAM Credentials, trades it for a session the broker serves as `dispatch-writer`, and asks that session for each profile's grant (`internal/dispatch/brokertokens`). Set with `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` or not at all. While a repository is in stage, drain or land mode, the boot asks for each of the broker's profiles and reads each such repository through each, one repository at a time, logs `merge bot profile served` or `merge bot profile refused` for each repository and profile, and refuses to start when a profile a repository's mode needs failed for that repository, or no broker is set: stage needs `GITHUB_MERGE_BOT_STAGE` and its `_WORKFLOWS` profile, drain and land also `GITHUB_MERGE_BOT_LAND`, its `_WORKFLOWS` profile and `GITHUB_DISPATCH_CHECKS`. A user name, a password, an `@` after its host, a query, a fragment or a path is refused, naming the setting alone: Dispatch builds every broker request on it."},
		{Name: "DISPATCH_BROKER_PROXY_URL", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and not refused or open other than through a refused setting of the same group, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_WINDOW_CI_GATE` gate a repository",
			Description: "URL of the broker's airlock proxy, an absolute http(s) URL with no credential. Every GitHub call and git push of the merge bot goes through it with the grant's placeholder, which the proxy swaps for the token it holds; the conflict worker's pushes and fetches for the bot go through it too."},
		{Name: "DISPATCH_BROKER_CA_FILE", Required: "when another of `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` is set and not refused or open other than through a refused setting of the same group, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_BOT_MODES` put a repository's merge bot in stage, drain or land mode, or accepted `DISPATCH_MERGE_WINDOW_REPOS` and `DISPATCH_MERGE_WINDOW_CI_GATE` gate a repository",
			Description: "File holding the PEM certificate of the airlock's authority, which the proxy's certificate for each GitHub host chains to, and the one root the merge bot's GitHub calls and pushes trust. Read at startup: a file that cannot be read or holds no certificate refuses startup, naming the setting and not the path."},
		{Name: "DISPATCH_TEST_BROKER_IAM_URL", Required: "no",
			Description: "Origin of a stand-in for Google's IAM Credentials, where a test process mints its purpose account's identity token for the broker in place of `https://iamcredentials.googleapis.com`, for an end-to-end test only and never a real deployment: an absolute http(s) URL with a host and no query or fragment. Read only beside `DISPATCH_BROKER_URL`. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var brokerSettings = []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}

func mergeBotBroker(env settingValues, writes func(accepted func(string) bool) bool, problems *settingProblems) brokertokens.Config {
	var cfg brokertokens.Config
	members := make([]togetherMember, len(brokerSettings))
	for i, name := range brokerSettings {
		members[i] = newTogetherMember(name, strings.TrimSpace(env.get(name)) != "")
		problems.judge(env, name, "invalid", func(view settingValues) error {
			raw := strings.TrimSpace(view.get(name))
			if raw == "" {
				return nil
			}
			var err error
			switch name {
			case "DISPATCH_BROKER_URL":
				cfg.BrokerURL, err = brokerURLSetting(raw)
			case "DISPATCH_BROKER_PROXY_URL":
				cfg.ProxyURL, err = httpURLSetting(name, "the airlock proxy's URL", raw)
			case "DISPATCH_BROKER_CA_FILE":
				cfg.CAFile = raw
				err = brokerCAFileRefusal(raw)
			}
			return err
		})
	}
	needed := false
	broker := problems.setTogether(members, func(accepted func(string) bool) bool {
		needed = writes(accepted)
		return needed
	}, func(unset []string) error {
		if needed {
			return fmt.Errorf("a merge bot in stage, drain or land mode, and the merge window's CI gate, write to GitHub with the secrets broker's profiles: set %s", strings.Join(unset, ", "))
		}
		return fmt.Errorf("DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are set together or not at all: %s %s unset",
			strings.Join(unset, " and "), pluralIs(len(unset)))
	})
	problems.judge(env, "DISPATCH_TEST_BROKER_IAM_URL", "invalid", func(view settingValues) error {
		return testHookURL(view, "DISPATCH_TEST_BROKER_IAM_URL", &cfg.IAMCredentialsURL)
	})
	problems.judge(env, "DISPATCH_TEST_BROKER_IAM_URL", "invalid", func(view settingValues) error {
		if strings.TrimSpace(view.get("DISPATCH_TEST_BROKER_IAM_URL")) == "" || view.get("DISPATCH_TEST_HOOKS") != "1" {
			return nil
		}
		if strings.TrimSpace(view.get("DISPATCH_BROKER_URL")) == "" {
			// An unset broker URL is required once another broker setting is set and
			// accepted, so the three decide it together and are read jointly.
			for _, name := range brokerSettings {
				view.get(name)
			}
			return errors.New("DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL")
		}
		return nil
	})
	if !broker.whole {
		return brokertokens.Config{}
	}
	return cfg
}

func brokerURLSetting(raw string) (string, error) {
	broker, err := httpURLSetting("DISPATCH_BROKER_URL", "the secrets broker's URL", raw)
	if err != nil {
		return "", err
	}
	if !cipherclient.TrustedBrokerURL(broker) {
		return "", errors.New("DISPATCH_BROKER_URL must be an https URL, or http on a loopback host: Dispatch sends its identity token there")
	}
	if parsed, err := url.Parse(broker); err != nil || parsed.Path != "" {
		return "", fmt.Errorf("DISPATCH_BROKER_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(broker))
	}
	return broker, nil
}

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
