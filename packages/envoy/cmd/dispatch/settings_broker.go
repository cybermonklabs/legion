package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/redact"
)

var _ = declareSettingGroup(settingGroup{
	Order: 55,
	Settings: []setting{
		{Name: "DISPATCH_BROKER_URL", Required: "when a repository's merge bot is in stage, drain or land mode",
			Description: "Base URL of the secrets broker the merge bot takes its GitHub profiles from. Use HTTPS or HTTP on loopback. Dispatch trades its AWS role token or the IAM Credentials token for `DISPATCH_BROKER_SERVICE_ACCOUNT` for the broker's `dispatch-writer` session. Set with `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE`. At boot Dispatch probes the profiles for each repository in stage, drain or land mode. A repository named in `DISPATCH_MERGE_BOT_PROFILES` uses its own prefix in place of `GITHUB_MERGE_BOT`. Stage mode requires the stage profile and its `_WORKFLOWS` variant. Drain and land also need the land profile, its `_WORKFLOWS` variant and `GITHUB_DISPATCH_CHECKS`. Dispatch waits and retries while a dependency is unavailable. The URL takes no path, credentials, `@` after the host, query or fragment."},
		{Name: "DISPATCH_BROKER_PROXY_URL", Required: "when DISPATCH_BROKER_URL is set",
			Description: "URL of the broker's Airlock proxy. Use an absolute HTTP or HTTPS URL without credentials. The proxy swaps the placeholder in each grant for its GitHub token, including fetches, pushes and ref deletes made using the merge bot's grants. The worker uses Dispatch's own App token to fetch proof of an owner's acceptance."},
		{Name: "DISPATCH_BROKER_CA_FILE", Required: "when DISPATCH_BROKER_URL is set",
			Description: "Path to the PEM trust bundle. Include the authority for certificates presented inside GitHub tunnels and, for an HTTPS proxy, the authority for the proxy endpoint. Dispatch reads the bundle at startup. An unreadable file or a file with no certificate refuses startup."},
		{Name: "DISPATCH_BROKER_SERVICE_ACCOUNT", Required: "when a Google deployment's merge window writes with the GitHub App's key",
			Description: "Google service account whose identity token Dispatch trades for its session at the secrets broker. The deployment's Kubernetes ServiceAccount may mint it through IAM Credentials. The broker lists the account as `dispatch-writer`. `gcp:Dispatch` renders it from `brokerServiceAccount`. The read-only merge window, `config check` and `migrate` open no writer session and accept it unset. An AWS deployment sets `DISPATCH_BROKER_AWS_TOKEN_FILE`."},
		{Name: brokertokens.AWSTokenFileSetting, Required: "when an AWS role uses the Airlock proxy",
			Description: "File holding Dispatch's short-lived AWS Security Token Service identity token. Atomically replace it with a fresh RS256 token for `BROKER_AWS_OIDC_AUDIENCE`. The broker lists the task's full role ARN as `dispatch-writer` in `BROKER_AWS_MACHINE_ROLES`. Set with `DISPATCH_BROKER_URL`, `DISPATCH_BROKER_PROXY_URL` and `DISPATCH_BROKER_CA_FILE`. An empty or whitespace-only path refuses startup. Dispatch reads the file on each exchange and waits for the first token if a profile required at startup cannot be checked yet."},
		{Name: "DISPATCH_MERGE_WRITER", Required: "no",
			Description: "Reserved for the operator-controlled identity of the GitHub App that the broker's writer profiles serve. This build does not use, parse or validate its value. A future build reads it at startup and refuses a deployment that enables writing without it. Format: `appID/slug,owner=installationID[,owner=installationID...]`. Set the value on an image containing this declaration before deploying the image that enforces it."},
	},
})

var brokerSettings = []string{"DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"}

func mergeBotBroker(env settingValues, problems *settingProblems) brokertokens.Config {
	awsFile := strings.TrimSpace(env.get(brokertokens.AWSTokenFileSetting))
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
		brokerIAMURL(env, false, problems)
		if awsFile != "" {
			problems.invalid(brokertokens.AWSTokenFileSetting, errors.New(brokertokens.AWSTokenFileSetting+" requires DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE"))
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
		brokerIAMURL(env, true, problems)
		return brokertokens.Config{}
	}
	broker, brokerErr := brokerURLSetting(values[0])
	problems.invalid("DISPATCH_BROKER_URL", brokerErr)
	proxy, proxyErr := httpURLSetting("DISPATCH_BROKER_PROXY_URL", "the airlock proxy's URL", values[1])
	problems.invalid("DISPATCH_BROKER_PROXY_URL", proxyErr)
	caErr := brokerCAFileRefusal(values[2])
	problems.invalid("DISPATCH_BROKER_CA_FILE", caErr)
	iam, iamTaken := brokerIAMURL(env, true, problems)
	if brokerErr != nil || proxyErr != nil || caErr != nil || !iamTaken {
		return brokertokens.Config{}
	}
	return brokertokens.Config{BrokerURL: broker, ProxyURL: proxy, CAFile: values[2], IAMCredentialsURL: iam,
		Account: strings.TrimSpace(env.get("DISPATCH_BROKER_SERVICE_ACCOUNT")), AWSTokenFile: awsFile}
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
