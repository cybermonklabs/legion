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
		{Name: "DISPATCH_BROKER_URL", Required: "when a repository's merge bot is in stage, drain or land mode",
			Description: "Base URL of the secrets broker the merge bot takes its GitHub profiles from: an https URL, or http on a loopback host, since Dispatch sends its identity token there. Dispatch mints the identity token of the Google service account that `DISPATCH_BROKER_SERVICE_ACCOUNT` names at IAM Credentials, trades it for a session the broker serves as `dispatch-writer`, and asks that session for each profile's grant (`internal/dispatch/brokertokens`). Set with `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE` or not at all. While a repository is in stage, drain or land mode, the boot asks for each of the broker's profiles and reads each such repository through each, one repository at a time, logs `merge bot profile served` or `merge bot profile refused` for each repository and profile, and refuses to start when a profile a repository's mode needs failed for that repository, or no broker is set: stage needs `GITHUB_MERGE_BOT_STAGE` and its `_WORKFLOWS` profile, drain and land also `GITHUB_MERGE_BOT_LAND`, its `_WORKFLOWS` profile and `GITHUB_DISPATCH_CHECKS`. A user name, a password, an `@` after its host, a query, a fragment or a path is refused, naming the setting alone: Dispatch builds every broker request on it."},
		{Name: "DISPATCH_BROKER_PROXY_URL", Required: "when DISPATCH_BROKER_URL is set",
			Description: "URL of the broker's airlock proxy, an absolute http(s) URL with no credential. Every GitHub call the merge bot makes with a grant goes through it with the grant's placeholder, which the proxy swaps for the token it holds; the conflict worker's staging fetches, pushes and ref deletes for the bot go through it too. The worker's fetch for the proof of an owner's acceptance does not: it carries a contents token of Dispatch's own App."},
		{Name: "DISPATCH_BROKER_CA_FILE", Required: "when DISPATCH_BROKER_URL is set",
			Description: "File holding the PEM certificate of the airlock's authority, which the proxy's certificate for each GitHub host chains to, and the one root that every GitHub call and git command through the proxy trusts. Read at startup: a file that cannot be read or holds no certificate refuses startup, naming the setting and not the path."},
		{Name: "DISPATCH_BROKER_SERVICE_ACCOUNT", Required: "when DISPATCH_BROKER_URL is set and the merge window writes with the GitHub App's key",
			Description: "Google service account whose identity token Dispatch mints at IAM Credentials and trades for its session at the secrets broker, which lists that account as the one account of `dispatch-writer`: the deployment's own account, which Dispatch's Kubernetes ServiceAccount may mint a token for. Legion names no default. Read only beside `DISPATCH_BROKER_URL`. A merge window that writes with the GitHub App's key refuses to start while `DISPATCH_BROKER_URL` is set and this is unset or blank, naming this setting; the read-only merge window, `config check` and `migrate` never open the broker and accept it unset."},
		{Name: "DISPATCH_MERGE_WRITER", Required: "no",
			Description: "Reserved for the operator-controlled identity of the GitHub App that the broker's writer profiles serve. This build does not use, parse or validate its value. A future build reads it at startup and refuses a deployment that enables writing without it. Format: `appID/slug,owner=installationID[,owner=installationID...]`. Set the value on an image containing this declaration before deploying the image that enforces it."},
		{Name: "DISPATCH_TEST_BROKER_IAM_URL", Required: "no",
			Description: "Origin of a stand-in for Google's IAM Credentials, where a test process mints its purpose account's identity token for the broker in place of `https://iamcredentials.googleapis.com`, for an end-to-end test only and never a real deployment: an absolute http(s) URL with a host and no query or fragment. Read only beside `DISPATCH_BROKER_URL`. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var brokerSettings = []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}

func mergeBotBroker(env settingValues, testHooksEnabled bool, problems *settingProblems) brokertokens.Config {
	values := make([]string, len(brokerSettings))
	var unset []string
	for i, name := range brokerSettings {
		values[i] = strings.TrimSpace(env.get(name))
		if values[i] == "" {
			unset = append(unset, name)
		}
	}
	switch len(unset) {
	case len(brokerSettings):
		if strings.TrimSpace(env.get("DISPATCH_TEST_BROKER_IAM_URL")) != "" {
			problems.invalid("DISPATCH_TEST_BROKER_IAM_URL", errors.New("DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL"))
		}
		return brokertokens.Config{}
	case 0:
	default:
		err := fmt.Errorf("DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are set together or not at all: %s %s unset",
			strings.Join(unset, " and "), pluralIs(len(unset)))
		for _, name := range unset {
			problems.invalid(name, err)
		}
		if values[0] != "" {
			_, brokerErr := brokerURLSetting(values[0])
			problems.invalid("DISPATCH_BROKER_URL", brokerErr)
		}
		if values[1] != "" {
			_, proxyErr := httpURLSetting("DISPATCH_BROKER_PROXY_URL", "the airlock proxy's URL", values[1])
			problems.invalid("DISPATCH_BROKER_PROXY_URL", proxyErr)
		}
		if values[2] != "" {
			problems.invalid("DISPATCH_BROKER_CA_FILE", brokerCAFileRefusal(values[2]))
		}
		var iam string
		problems.invalid("DISPATCH_TEST_BROKER_IAM_URL", testHookURL(env, "DISPATCH_TEST_BROKER_IAM_URL", testHooksEnabled, &iam))
		return brokertokens.Config{}
	}
	broker, brokerErr := brokerURLSetting(values[0])
	problems.invalid("DISPATCH_BROKER_URL", brokerErr)
	proxy, proxyErr := httpURLSetting("DISPATCH_BROKER_PROXY_URL", "the airlock proxy's URL", values[1])
	problems.invalid("DISPATCH_BROKER_PROXY_URL", proxyErr)
	caErr := brokerCAFileRefusal(values[2])
	problems.invalid("DISPATCH_BROKER_CA_FILE", caErr)
	cfg := brokertokens.Config{BrokerURL: broker, ProxyURL: proxy, CAFile: values[2], Account: strings.TrimSpace(env.get("DISPATCH_BROKER_SERVICE_ACCOUNT"))}
	iamErr := testHookURL(env, "DISPATCH_TEST_BROKER_IAM_URL", testHooksEnabled, &cfg.IAMCredentialsURL)
	problems.invalid("DISPATCH_TEST_BROKER_IAM_URL", iamErr)
	if brokerErr != nil || proxyErr != nil || caErr != nil || iamErr != nil {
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
